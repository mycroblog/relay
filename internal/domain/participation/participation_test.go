// SPDX-License-Identifier: AGPL-3.0-only

package participation_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	p "github.com/mycroblog/relay/internal/domain/participation"
)

func relay() p.Relay {
	n := 0
	return p.Relay{Actor: "https://relay.example/actor", NewID: func() string { n++; return fmt.Sprintf("https://relay.example/activities/%d", n) }}
}

var (
	mastodonActor = p.Actor{ID: "https://mastodon.example/actor", Type: "Application", Inbox: "https://mastodon.example/actor/inbox", SharedInbox: "https://mastodon.example/inbox"}
	akkomaActor   = p.Actor{ID: "https://akkoma.example/relay", Type: "Application", SharedInbox: "https://akkoma.example/inbox"} // a null inbox
)

func follow(id, object string) p.FollowActivity {
	raw, _ := json.Marshal(map[string]any{"id": id, "type": "Follow", "actor": "https://x.example/actor", "object": object})
	return p.FollowActivity{ID: id, Object: object, Raw: raw}
}

func kinds(rs []p.Response) []p.Kind {
	var out []p.Kind
	for _, r := range rs {
		out = append(out, r.Kind)
	}
	return out
}

func eq(a, b []p.Kind) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

func TestFollowByApproval(t *testing.T) {
	r := relay()
	got, rs, err := p.OnFollow(r, nil, mastodonActor, follow("f1", p.Public), p.ByApproval)
	if err != nil || got.Approval != p.Pending || len(rs) != 0 {
		t.Fatalf("%+v %v %v", got, rs, err)
	}
	if got.Host != "mastodon.example" || got.Method != p.Mastodon || got.Inbox != mastodonActor.SharedInbox {
		t.Errorf("%+v", got)
	}
	got, rs, err = p.Approve(r, got)
	if err != nil || got.Approval != p.Accepted || got.Delivery != p.AwaitingAccept || !eq(kinds(rs), []p.Kind{p.Accept}) {
		t.Fatalf("%+v %v %v", got, kinds(rs), err)
	}
	// The Accept embeds the Follow as it arrived.
	var a struct {
		Type   string          `json:"type"`
		Actor  string          `json:"actor"`
		Object json.RawMessage `json:"object"`
	}
	_ = json.Unmarshal(rs[0].Body, &a)
	if a.Type != "Accept" || a.Actor != r.Actor || string(a.Object) != string(got.Follow) {
		t.Errorf("%s", rs[0].Body)
	}
	got = p.Delivered(got, rs[0])
	if got.Delivery != p.Delivering || !got.AcceptDelivered {
		t.Errorf("after the Accept: %+v", got)
	}
}

func TestFollowOpenLitePub(t *testing.T) {
	r := relay()
	got, rs, err := p.OnFollow(r, nil, akkomaActor, follow("f1", r.Actor), p.Open)
	if err != nil || got.Method != p.LitePub || !eq(kinds(rs), []p.Kind{p.Accept, p.Follow}) {
		t.Fatalf("%+v %v %v", got, kinds(rs), err)
	}
	if got.Inbox != akkomaActor.SharedInbox {
		t.Errorf("Akkoma's null inbox: %s", got.Inbox)
	}
	if got.FollowBack == nil || got.FollowBack.State != "sent" {
		t.Fatalf("%+v", got.FollowBack)
	}
	first := got.FollowBack.ID
	// The server answers the follow-back; the participation does not change.
	before := got
	got, ok := p.FollowBackAnswered(got, first, false)
	if !ok || got.FollowBack.State != "rejected" || got.Approval != before.Approval || got.Delivery != before.Delivery {
		t.Errorf("%+v", got)
	}
	// It leaves with the Follow it joined with: the follow-back is undone.
	got, rs, changed := p.OnUndo(r, got, "f1")
	if !changed || got.Approval != p.Left || !eq(kinds(rs), []p.Kind{p.Undo}) {
		t.Fatalf("%+v %v", got, kinds(rs))
	}
	// It joins again: a new follow-back id (Akkoma ignores a repeated one).
	got, _, _ = p.OnFollow(r, &got, akkomaActor, follow("f2", r.Actor), p.Open)
	if got.FollowBack == nil || got.FollowBack.ID == first {
		t.Errorf("the follow-back id: %+v", got.FollowBack)
	}
}

func TestUndoMustNameTheFollow(t *testing.T) {
	r := relay()
	got, _, _ := p.OnFollow(r, nil, mastodonActor, follow("f1", p.Public), p.Open)
	got, _, _ = p.OnFollow(r, &got, mastodonActor, follow("f2", p.Public), p.Open)
	// A late Undo of the first Follow ends nothing (FR-105).
	if _, _, changed := p.OnUndo(r, got, "f1"); changed {
		t.Error("an Undo of an older Follow")
	}
	if next, _, changed := p.OnUndo(r, got, "f2"); !changed || next.Approval != p.Left {
		t.Error("an Undo of the Follow in force")
	}
}

func TestFollowAgainWhileAccepted(t *testing.T) {
	r := relay()
	got, rs, _ := p.OnFollow(r, nil, mastodonActor, follow("f1", p.Public), p.Open)
	got = p.Delivered(got, rs[0])
	// The same server switches to LitePub: new method, inbox, Accept and follow-back; the delivery goes on.
	got, rs, err := p.OnFollow(r, &got, mastodonActor, follow("f2", r.Actor), p.ByApproval)
	if err != nil || got.Method != p.LitePub || got.Inbox != mastodonActor.Inbox || got.Delivery != p.Delivering || !eq(kinds(rs), []p.Kind{p.Accept, p.Follow}) {
		t.Fatalf("%+v %v %v", got, kinds(rs), err)
	}
	// And back: the follow-back is undone.
	got, rs, _ = p.OnFollow(r, &got, mastodonActor, follow("f3", p.Public), p.ByApproval)
	if got.FollowBack != nil || !eq(kinds(rs), []p.Kind{p.Accept, p.Undo}) {
		t.Fatalf("%+v %v", got, kinds(rs))
	}
}

func TestRefuse(t *testing.T) {
	r := relay()
	got, rs, _ := p.OnFollow(r, nil, akkomaActor, follow("f1", r.Actor), p.Open)
	accept := rs[0]
	got, rs, err := p.Refuse(r, got)
	if err != nil || got.Approval != p.Rejected || got.Delivery != p.NotDelivering || !eq(kinds(rs), []p.Kind{p.Reject, p.Undo}) {
		t.Fatalf("%+v %v %v", got, kinds(rs), err)
	}
	// The Accept reserved before is stale now; the Undo is not.
	if !accept.Stale(got) || rs[1].Stale(got) {
		t.Error("staleness")
	}
	// A Follow from a rejected server stays rejected, and is told so again.
	got, rs, _ = p.OnFollow(r, &got, akkomaActor, follow("f2", r.Actor), p.Open)
	if got.Approval != p.Rejected || !eq(kinds(rs), []p.Kind{p.Reject}) {
		t.Fatalf("%+v %v", got, kinds(rs))
	}
	// Only the operator brings it back.
	got, rs, err = p.Approve(r, got)
	if err != nil || got.Approval != p.Accepted || !eq(kinds(rs), []p.Kind{p.Accept, p.Follow}) {
		t.Fatalf("%+v %v %v", got, kinds(rs), err)
	}
}

func TestPause(t *testing.T) {
	r := relay()
	got, rs, _ := p.OnFollow(r, nil, mastodonActor, follow("f1", p.Public), p.Open)
	got, _ = p.Pause(got)
	got = p.Delivered(got, rs[0]) // the Accept arrives while paused
	if got.Delivery != p.PausedOperator {
		t.Fatalf("%+v", got)
	}
	got, err := p.Resume(got)
	if err != nil || got.Delivery != p.Delivering {
		t.Fatalf("%+v %v", got, err)
	}
	got, _ = p.PauseAuto(got)
	if got, _ = p.Resume(got); got.Delivery != p.Delivering {
		t.Errorf("%+v", got)
	}
	if _, err := p.Resume(got); !errors.Is(err, p.ErrState) {
		t.Errorf("resume what runs: %v", err)
	}
}

func TestFollowRefusals(t *testing.T) {
	r := relay()
	person := mastodonActor
	person.Type = "Person"
	if _, _, err := p.OnFollow(r, nil, person, follow("f", p.Public), p.Open); !errors.Is(err, p.ErrNotServer) {
		t.Errorf("a person: %v", err)
	}
	if _, _, err := p.OnFollow(r, nil, mastodonActor, follow("f", "https://relay.example/users/x"), p.Open); !errors.Is(err, p.ErrTarget) {
		t.Errorf("another target: %v", err)
	}
	none := mastodonActor
	none.Inbox, none.SharedInbox = "", ""
	if _, _, err := p.OnFollow(r, nil, none, follow("f", p.Public), p.Open); !errors.Is(err, p.ErrNoInbox) {
		t.Errorf("no inbox: %v", err)
	}
}

func TestBlocked(t *testing.T) {
	blocks := []string{"bad.example", "evil.test"}
	for h, want := range map[string]bool{
		"bad.example": true, "BAD.example.": true, "sub.bad.example": true, "bad.example:443": true,
		"notbad.example": false, "example": false, "good.example": false,
	} {
		if p.Blocked(h, blocks) != want {
			t.Errorf("%s", h)
		}
	}
}

// A server that joins again while the relay's follow-back is not accepted gets a new follow-back.
func TestFollowBackSentAgain(t *testing.T) {
	r := relay()
	got, _, _ := p.OnFollow(r, nil, akkomaActor, follow("f1", r.Actor), p.Open)
	first := got.FollowBack.ID
	got, rs, _ := p.OnFollow(r, &got, akkomaActor, follow("f2", r.Actor), p.Open)
	if !eq(kinds(rs), []p.Kind{p.Accept, p.Undo, p.Follow}) || got.FollowBack.ID == first {
		t.Fatalf("not accepted: %v %+v", kinds(rs), got.FollowBack)
	}
	got, _ = p.FollowBackAnswered(got, got.FollowBack.ID, true)
	accepted := got.FollowBack.ID
	got, rs, _ = p.OnFollow(r, &got, akkomaActor, follow("f3", r.Actor), p.Open)
	if !eq(kinds(rs), []p.Kind{p.Accept}) || got.FollowBack.ID != accepted {
		t.Fatalf("accepted: %v %+v", kinds(rs), got.FollowBack)
	}
}
