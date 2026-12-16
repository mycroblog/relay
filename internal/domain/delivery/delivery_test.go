// SPDX-License-Identifier: AGPL-3.0-only

package delivery_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

var (
	mastodon   = delivery.CapabilitiesOf("mastodon", "4.7.3")
	misskey    = delivery.CapabilitiesOf("Misskey", "2026.10.0")
	gotosocial = delivery.CapabilitiesOf("gotosocial", "0.22.1")
	akkoma     = delivery.CapabilitiesOf("akkoma", "3.20.0")
	my         = delivery.CapabilitiesOf("my", "v0.3.2")
	unknown    = delivery.CapabilitiesOf("pleroma", "2.7")
)

func to(c delivery.Capabilities) delivery.Receiver {
	return delivery.Receiver{Host: "to.example", Caps: c}
}

var (
	unsigned = kernel.Signatures{LD: kernel.Absent, Proof: kernel.Absent}
	ld       = kernel.Signatures{LD: kernel.Valid, Proof: kernel.Absent}
	proof    = kernel.Signatures{LD: kernel.Absent, Proof: kernel.Valid}
	broken   = kernel.Signatures{LD: kernel.Invalid, Proof: kernel.Absent}
)

func rec(kind kernel.Kind, sig kernel.Signatures) kernel.Record {
	return kernel.Record{Kind: kind, Sender: "from.example", Signatures: sig, Object: "https://from.example/n/1"}
}

func TestChoose(t *testing.T) {
	edit := rec(kernel.Update, unsigned)
	edit.Create = "https://from.example/n/1/activity"
	relayedBoost := rec(kernel.Boost, unsigned)
	relayedBoost.Relayed = true
	cases := []struct {
		name   string
		r      kernel.Record
		to     delivery.Capabilities
		sender delivery.Capabilities
		want   delivery.Choice
	}{
		// 2: new posts.
		{"signed create to Mastodon", rec(kernel.Create, ld), mastodon, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		{"proof to Mastodon", rec(kernel.Create, proof), mastodon, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		{"proof to Misskey", rec(kernel.Create, proof), misskey, mastodon, delivery.Choice{Form: delivery.AnnouncePost}},
		{"broken signature to Mastodon", rec(kernel.Create, broken), mastodon, mastodon, delivery.Choice{Form: delivery.AnnouncePost}},
		{"unsigned create to GoToSocial", rec(kernel.Create, unsigned), gotosocial, gotosocial, delivery.Choice{Form: delivery.AsOriginal}},
		{"unsigned create to my", rec(kernel.Create, unsigned), my, gotosocial, delivery.Choice{Form: delivery.AsOriginal}},
		{"signed create to Akkoma", rec(kernel.Create, ld), akkoma, mastodon, delivery.Choice{Form: delivery.AnnouncePost}},
		{"unsigned create to an unknown", rec(kernel.Create, unsigned), unknown, mastodon, delivery.Choice{Form: delivery.AnnouncePost}},
		{"signed create to an unknown", rec(kernel.Create, ld), unknown, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		// 3: boosts.
		{"signed boost to Misskey", rec(kernel.Boost, ld), misskey, misskey, delivery.Choice{Form: delivery.AsOriginal}},
		{"unsigned boost to Mastodon", rec(kernel.Boost, unsigned), mastodon, gotosocial, delivery.Choice{Form: delivery.AnnouncePost}},
		{"boost to GoToSocial", rec(kernel.Boost, ld), gotosocial, mastodon, delivery.Choice{Form: delivery.AnnouncePost}},
		{"boost of a relayed post", relayedBoost, mastodon, mastodon, delivery.Choice{}},
		{"boost to my", rec(kernel.Boost, unsigned), my, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		{"server's boost to Mastodon", rec(kernel.ServerBoost, unsigned), mastodon, akkoma, delivery.Choice{Form: delivery.AnnouncePost}},
		{"server's boost to my", rec(kernel.ServerBoost, unsigned), my, akkoma, delivery.Choice{Form: delivery.AnnouncePost}},
		{"signed server's boost to an unknown", rec(kernel.ServerBoost, ld), unknown, akkoma, delivery.Choice{Form: delivery.AnnouncePost}},
		// 4: edits.
		{"signed edit to Mastodon", rec(kernel.Update, ld), mastodon, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		{"unsigned edit to Mastodon", edit, mastodon, mastodon, delivery.Choice{Form: delivery.AnnounceCreate}},
		{"unsigned edit from GoToSocial to Mastodon", edit, mastodon, gotosocial, delivery.Choice{Form: delivery.AsOriginal}},
		{"unsigned edit to Mastodon, Create unknown", rec(kernel.Update, unsigned), mastodon, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		{"edit to Misskey", edit, misskey, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		{"edit to Akkoma", edit, akkoma, mastodon, delivery.Choice{}},
		// 7: delayed for those that fetch again, when the sender caches.
		{"Mastodon's edit to my", rec(kernel.Update, ld), my, mastodon, delivery.Choice{Form: delivery.AsOriginal, Delayed: true}},
		{"Mastodon's edit to GoToSocial", edit, gotosocial, mastodon, delivery.Choice{Form: delivery.AsOriginal, Delayed: true}},
		{"Misskey's edit to my", edit, my, misskey, delivery.Choice{Form: delivery.AsOriginal}},
		{"Mastodon's profile to my", rec(kernel.ActorUpdate, ld), my, mastodon, delivery.Choice{Form: delivery.AsOriginal, Delayed: true}},
		{"Misskey's profile to my", rec(kernel.ActorUpdate, ld), my, misskey, delivery.Choice{Form: delivery.AsOriginal}},
		{"a deletion of the author to my", rec(kernel.ActorDelete, ld), my, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		// 5, 6.
		{"delete to Misskey", rec(kernel.Delete, unsigned), misskey, gotosocial, delivery.Choice{Form: delivery.AsOriginal}},
		{"delete to Akkoma", rec(kernel.Delete, ld), akkoma, mastodon, delivery.Choice{}},
		{"profile to GoToSocial", rec(kernel.ActorUpdate, ld), gotosocial, mastodon, delivery.Choice{Form: delivery.AsOriginal}},
		{"like to an unknown", rec(kernel.Like, unsigned), unknown, misskey, delivery.Choice{Form: delivery.AsOriginal}},
		{"pin to Mastodon", rec(kernel.Pin, ld), mastodon, misskey, delivery.Choice{Form: delivery.AsOriginal}},
		{"undo to Akkoma", rec(kernel.Undo, unsigned), akkoma, misskey, delivery.Choice{}},
	}
	for _, c := range cases {
		if got := delivery.Choose(c.r, to(c.to), c.sender); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	// 1: not to the sender.
	r := rec(kernel.Create, ld)
	if got := delivery.Choose(r, delivery.Receiver{Host: "from.example", Caps: mastodon}, mastodon); got.Form != delivery.Skip {
		t.Fatal(got)
	}
}

func TestAnnounce(t *testing.T) {
	relay := delivery.Relay{Actor: "https://relay.example/actor", Followers: "https://relay.example/followers", Host: "relay.example"}
	r := kernel.Record{ID: "0190a000-0000-7000-8000-000000000001", Object: "https://a.example/n/1", Create: "https://a.example/n/1/activity",
		Received: time.Date(2026, 12, 13, 1, 2, 3, 4, time.UTC), Body: []byte(`{"original":true}`)}
	var a map[string]any
	if err := json.Unmarshal(delivery.Body(relay, r, delivery.AnnouncePost), &a); err != nil {
		t.Fatal(err)
	}
	cc, _ := a["cc"].([]any)
	if a["type"] != "Announce" || a["actor"] != relay.Actor || a["object"] != r.Object || cc == nil || len(cc) != 0 ||
		a["to"].([]any)[0] != relay.Followers || a["id"] != "https://relay.example/activities/"+r.ID+"/announce" ||
		a["published"] != "2026-12-13T01:02:03Z" {
		t.Fatalf("%v", a)
	}
	if err := json.Unmarshal(delivery.Body(relay, r, delivery.AnnounceCreate), &a); err != nil || a["object"] != r.Create ||
		a["id"] != "https://relay.example/activities/"+r.ID+"/announce-create" {
		t.Fatalf("%v %v", a, err)
	}
	if string(delivery.Body(relay, r, delivery.AsOriginal)) != `{"original":true}` {
		t.Fatal("the original is the bytes as they came")
	}
	first, again := delivery.Body(relay, r, delivery.AnnouncePost), delivery.Body(relay, r, delivery.AnnouncePost)
	if string(first) != string(again) {
		t.Fatal("not stable")
	}
}

func TestClassify(t *testing.T) {
	for status, want := range map[int]delivery.Outcome{
		200: delivery.Delivered, 202: delivery.Delivered, 0: delivery.Unwell, 408: delivery.Unwell, 429: delivery.Unwell,
		500: delivery.Unwell, 502: delivery.Unwell, 503: delivery.Unwell, 501: delivery.Refused, 400: delivery.Refused,
		401: delivery.Refused, 403: delivery.Refused, 404: delivery.Refused, 410: delivery.Refused, 422: delivery.Refused,
		302: delivery.Refused,
	} {
		if got := delivery.Classify(status, 0); got.Outcome != want {
			t.Errorf("%d: %v", status, got)
		}
	}
	if r := delivery.Classify(http.StatusTooManyRequests, time.Minute); r.RetryAfter != time.Minute {
		t.Fatal(r)
	}
	if r := delivery.Classify(http.StatusGone, 0); r.Reason != "status 410" {
		t.Fatal(r)
	}
}

func TestGroups(t *testing.T) {
	seen := map[int]bool{}
	for i := range 200 {
		host := string(rune('a'+i%26)) + string(rune('a'+i/26)) + ".example"
		g, c := delivery.GroupOf(host, false), delivery.GroupOf(host, true)
		if g < 0 || g >= delivery.Groups || c != g+delivery.Groups {
			t.Fatal(g, c)
		}
		seen[g] = true
	}
	if len(seen) != delivery.Groups {
		t.Fatal(seen)
	}
	for _, w := range []int{1, 3, 8, kernel.Partitions} {
		all := map[int]bool{}
		for r := range delivery.Ranges(w) {
			for _, p := range delivery.PartitionsOf(r, w) {
				if all[p] {
					t.Fatal(w, p)
				}
				all[p] = true
			}
		}
		if len(all) != kernel.Partitions {
			t.Fatal(w, len(all))
		}
	}
	if delivery.ValidWidth(0) || delivery.ValidWidth(kernel.Partitions+1) || !delivery.ValidWidth(4) {
		t.Fatal("ValidWidth")
	}
}

func TestBackoff(t *testing.T) {
	for _, c := range []struct {
		failures   int
		retryAfter time.Duration
		want       time.Duration
	}{
		{1, 0, delivery.MinBackoff}, {2, 0, 2 * delivery.MinBackoff}, {4, 0, 8 * delivery.MinBackoff},
		{40, 0, delivery.MaxBackoff}, {1, 5 * time.Minute, 5 * time.Minute}, {1, 72 * time.Hour, delivery.MaxRetryAfter},
	} {
		if got := delivery.Backoff(c.failures, c.retryAfter); got != c.want {
			t.Errorf("%d %v: %v", c.failures, c.retryAfter, got)
		}
	}
}

func TestAdmits(t *testing.T) {
	tags := filter.Condition{IncludeTags: []string{"go"}}.Normalized()
	goPost := filter.NewAttributes([]string{"#Go"}, []string{"en"})
	other := filter.NewAttributes([]string{"rust"}, nil)
	for _, c := range []struct {
		name string
		cond filter.Condition
		kind kernel.Kind
		f    delivery.Facts
		want bool
	}{
		{"no condition", filter.Condition{}, kernel.Create, delivery.Facts{}, true},
		{"matching post", tags, kernel.Create, delivery.Facts{Known: true, Attrs: goPost}, true},
		{"other post", tags, kernel.Create, delivery.Facts{Known: true, Attrs: other}, false},
		{"unknown post", tags, kernel.Boost, delivery.Facts{}, false},
		{"edit into the condition", tags, kernel.Update, delivery.Facts{Known: true, Attrs: goPost, Before: &other}, true},
		{"edit out of the condition", tags, kernel.Update, delivery.Facts{Known: true, Attrs: other, Before: &goPost}, true},
		{"edit outside", tags, kernel.Update, delivery.Facts{Known: true, Attrs: other, Before: &other}, false},
		{"edit without history", tags, kernel.Update, delivery.Facts{Known: true, Attrs: other}, false},
		{"like of an unknown post", tags, kernel.Like, delivery.Facts{}, false},
		{"pin of a matching post", tags, kernel.Pin, delivery.Facts{Known: true, Attrs: goPost}, true},
		{"delete", tags, kernel.Delete, delivery.Facts{}, true},
		{"unpin", tags, kernel.Unpin, delivery.Facts{}, true},
		{"undo", tags, kernel.Undo, delivery.Facts{}, true},
		{"author update", tags, kernel.ActorUpdate, delivery.Facts{}, true},
	} {
		if got := delivery.Admits(c.cond, c.kind, c.f); got != c.want {
			t.Errorf("%s: %t", c.name, got)
		}
	}
}
