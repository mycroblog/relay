// SPDX-License-Identifier: AGPL-3.0-only

package intake_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

const (
	public = "https://www.w3.org/ns/activitystreams#Public"
	alice  = "https://a.example/users/alice"
)

var fromA = intake.Sender{Host: "a.example", ServerActor: "https://a.example/actor"}

func body(t *testing.T, v map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func note(id string, extra map[string]any) map[string]any {
	n := map[string]any{"id": id, "type": "Note", "attributedTo": alice, "to": []string{public}}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

func TestClassify(t *testing.T) {
	post := "https://a.example/notes/1"
	cases := []struct {
		name   string
		a      map[string]any
		kind   kernel.Kind
		drop   intake.Drop
		object string
		vis    kernel.Visibility
	}{
		{"public create", map[string]any{"id": post + "/activity", "type": "Create", "actor": alice, "to": []string{public}, "object": note(post, nil)},
			kernel.Create, "", post, kernel.Public},
		{"unlisted create", map[string]any{"id": post + "/activity", "type": "Create", "actor": alice, "to": []string{alice + "/followers"}, "cc": public, "object": note(post, nil)},
			kernel.Create, "", post, kernel.Unlisted},
		{"addressing of the object", map[string]any{"id": post + "/activity", "type": "Create", "actor": alice, "object": note(post, nil)},
			kernel.Create, "", post, kernel.Public},
		{"followers only", map[string]any{"id": post + "/activity", "type": "Create", "actor": alice, "to": alice + "/followers", "object": note(post, nil)},
			kernel.Create, intake.NotPublic, post, ""},
		{"post of another host", map[string]any{"id": post + "/activity", "type": "Create", "actor": alice, "to": public, "object": note("https://b.example/notes/1", nil)},
			kernel.Create, intake.NotOwn, "https://b.example/notes/1", ""},
		{"post of another author", map[string]any{"id": post + "/activity", "type": "Create", "actor": alice, "to": public, "object": note(post, map[string]any{"attributedTo": "https://a.example/users/bob"})},
			kernel.Create, intake.NotOwn, post, ""},
		{"activity of another host", map[string]any{"id": "https://b.example/1", "type": "Create", "actor": alice, "to": public, "object": note(post, nil)},
			"", intake.NotOwn, "", ""},
		{"edit", map[string]any{"id": post + "#update", "type": "Update", "actor": alice, "to": public, "object": note(post, nil)},
			kernel.Update, "", post, kernel.Public},
		{"profile", map[string]any{"id": alice + "#update", "type": "Update", "actor": alice, "to": public, "object": map[string]any{"id": alice, "type": "Person"}},
			kernel.ActorUpdate, "", alice, ""},
		{"profile of another", map[string]any{"id": alice + "#update", "type": "Update", "actor": alice, "object": map[string]any{"id": "https://a.example/users/bob", "type": "Person"}},
			kernel.ActorUpdate, intake.NotOwn, "https://a.example/users/bob", ""},
		{"delete", map[string]any{"id": post + "#delete", "type": "Delete", "actor": alice, "object": map[string]any{"id": post, "type": "Tombstone"}},
			kernel.Delete, "", post, ""},
		{"delete of another host", map[string]any{"id": post + "#delete", "type": "Delete", "actor": alice, "object": "https://b.example/notes/1"},
			kernel.Delete, intake.NotOwn, "https://b.example/notes/1", ""},
		{"account deleted", map[string]any{"id": alice + "#delete", "type": "Delete", "actor": alice, "object": alice},
			kernel.ActorDelete, "", alice, ""},
		{"boost of another host", map[string]any{"id": alice + "/boosts/1", "type": "Announce", "actor": alice, "to": public, "object": "https://b.example/notes/1"},
			kernel.Boost, "", "https://b.example/notes/1", kernel.Public},
		{"boost embedded", map[string]any{"id": alice + "/boosts/1", "type": "Announce", "actor": alice, "to": public, "object": note(post, nil)},
			kernel.Boost, intake.NotURI, post, ""},
		{"boost to followers", map[string]any{"id": alice + "/boosts/1", "type": "Announce", "actor": alice, "to": alice + "/followers", "object": post},
			kernel.Boost, intake.NotPublic, post, ""},
		{"server's boost", map[string]any{"id": "https://a.example/activities/1", "type": "Announce", "actor": fromA.ServerActor, "to": fromA.ServerActor + "/followers", "object": post},
			kernel.ServerBoost, "", post, ""},
		{"server's boost of another host", map[string]any{"id": "https://a.example/activities/1", "type": "Announce", "actor": fromA.ServerActor, "object": "https://b.example/notes/1"},
			kernel.ServerBoost, intake.NotOwn, "https://b.example/notes/1", ""},
		{"move", map[string]any{"id": alice + "#move", "type": "Move", "actor": alice, "object": alice, "target": "https://c.example/users/alice"},
			kernel.Move, "", alice, ""},
		{"move of another", map[string]any{"id": alice + "#move", "type": "Move", "actor": alice, "object": "https://a.example/users/bob", "target": alice},
			kernel.Move, intake.NotOwn, alice, ""},
		{"pin", map[string]any{"id": alice + "#add", "type": "Add", "actor": alice, "object": post, "target": alice + "/collections/featured"},
			kernel.Pin, "", post, ""},
		{"unpin", map[string]any{"id": alice + "#remove", "type": "Remove", "actor": alice, "object": post, "target": map[string]any{"id": alice + "/collections/featured"}},
			kernel.Unpin, "", post, ""},
		{"pin of another host's post", map[string]any{"id": alice + "#add", "type": "Add", "actor": alice, "object": "https://b.example/notes/1", "target": alice + "/collections/featured"},
			kernel.Pin, intake.NotOwn, "https://b.example/notes/1", ""},
		{"like", map[string]any{"id": alice + "#like", "type": "Like", "actor": alice, "object": "https://b.example/notes/1"},
			kernel.Like, "", "https://b.example/notes/1", ""},
		{"reaction", map[string]any{"id": alice + "#react", "type": "EmojiReact", "actor": alice, "object": "https://b.example/notes/1", "content": "👍"},
			kernel.Like, "", "https://b.example/notes/1", ""},
		{"undo boost", map[string]any{"id": alice + "#undo", "type": "Undo", "actor": alice, "object": map[string]any{"id": alice + "/boosts/1", "type": "Announce", "actor": alice, "object": "https://b.example/notes/1"}},
			kernel.Undo, "", alice + "/boosts/1", ""},
		{"undo by URI", map[string]any{"id": alice + "#undo", "type": "Undo", "actor": alice, "object": alice + "/likes/1"},
			kernel.Undo, "", alice + "/likes/1", ""},
		{"undo of another's boost", map[string]any{"id": alice + "#undo", "type": "Undo", "actor": alice, "object": map[string]any{"id": alice + "/boosts/1", "type": "Announce", "actor": "https://a.example/users/bob"}},
			kernel.Undo, intake.NotOwn, alice + "/boosts/1", ""},
		{"undo of a block", map[string]any{"id": alice + "#undo", "type": "Undo", "actor": alice, "object": map[string]any{"id": alice + "/blocks/1", "type": "Block", "actor": alice}},
			kernel.Undo, intake.Unsupported, alice + "/blocks/1", ""},
		{"block", map[string]any{"id": alice + "#block", "type": "Block", "actor": alice, "object": "https://b.example/users/bob"},
			"", intake.Unsupported, "https://b.example/users/bob", ""},
		{"type as an array", map[string]any{"id": post + "#delete", "type": []string{"Delete"}, "actor": alice, "object": post},
			kernel.Delete, "", post, ""},
	}
	for _, c := range cases {
		d, drop, err := intake.Classify(body(t, c.a), fromA)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if drop != c.drop || d.Kind != c.kind || d.Object != c.object || (c.drop == "" && d.Visibility != c.vis) {
			t.Errorf("%s: kind %q drop %q object %q visibility %q", c.name, d.Kind, drop, d.Object, d.Visibility)
		}
	}
}

func TestClassifyMalformed(t *testing.T) {
	for name, b := range map[string]string{
		"not JSON":    `[`,
		"no id":       `{"type":"Delete","actor":"` + alice + `","object":"` + alice + `"}`,
		"no type":     `{"id":"` + alice + `#d","actor":"` + alice + `","object":"` + alice + `"}`,
		"http actor":  `{"id":"http://a.example/1","type":"Delete","actor":"http://a.example/users/alice","object":"x"}`,
		"no object":   `{"id":"` + alice + `#d","type":"Delete","actor":"` + alice + `"}`,
		"null object": `{"id":"` + alice + `#d","type":"Like","actor":"` + alice + `","object":null}`,
	} {
		if _, _, err := intake.Classify([]byte(b), fromA); !errors.Is(err, intake.ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestClassifySenderHost(t *testing.T) {
	a := map[string]any{"id": "https://b.example/1", "type": "Delete", "actor": "https://b.example/users/bob", "object": "https://b.example/users/bob"}
	if _, drop, err := intake.Classify(body(t, a), fromA); err != nil || drop != intake.NotOwn {
		t.Fatalf("%q %v", drop, err)
	}
}

func TestAttributes(t *testing.T) {
	post := "https://a.example/notes/1"
	a := map[string]any{"id": post + "/activity", "type": "Create", "actor": alice, "to": public, "object": note(post, map[string]any{
		"tag": []any{
			map[string]any{"type": "Hashtag", "name": "#Relay", "href": "https://a.example/tags/relay"},
			map[string]any{"type": "Mention", "name": "@bob"},
			map[string]any{"type": "Hashtag", "name": "#ＧＯ"},
		},
		"contentMap": map[string]any{"en-US": "hi", "ja": "やあ"},
	})}
	d, _, err := intake.Classify(body(t, a), fromA)
	if err != nil || d.Post == nil {
		t.Fatal(err)
	}
	want := filter.NewAttributes([]string{"relay", "go"}, []string{"en", "ja"})
	if !equal(d.Post.Tags, want.Tags) || !equal(d.Post.Langs, want.Langs) {
		t.Fatalf("%+v", d.Post)
	}
	// One tag that is not an array, and no language.
	a["object"] = note(post, map[string]any{"tag": map[string]any{"type": "Hashtag", "name": "#one"}})
	d, _, _ = intake.Classify(body(t, a), fromA)
	if !equal(d.Post.Tags, []string{"one"}) || len(d.Post.Langs) != 0 {
		t.Fatalf("%+v", d.Post)
	}
	// A post that is only a URI has no attributes.
	a["object"] = post
	if d, _, _ = intake.Classify(body(t, a), fromA); d.Post != nil {
		t.Fatal(d.Post)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
