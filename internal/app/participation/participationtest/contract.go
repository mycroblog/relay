// SPDX-License-Identifier: AGPL-3.0-only

// Package participationtest is the contract test of the participation module's store: every adapter runs it.
package participationtest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	app "github.com/mycroblog/relay/internal/app/participation"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
	"github.com/mycroblog/relay/internal/domain/participation"
)

// Store runs the contract on an empty store. rewind moves back every time that the store holds, as if the duration had
// passed.
func Store(t *testing.T, s app.Store, rewind func(time.Duration)) {
	t.Run("settings", func(t *testing.T) { settings(t, s) })
	t.Run("update", func(t *testing.T) { update(t, s) })
	t.Run("responses", func(t *testing.T) { responses(t, s, rewind) })
	t.Run("blocks", func(t *testing.T) { blocks(t, s) })
	t.Run("software", func(t *testing.T) { software(t, s) })
	t.Run("conditions", func(t *testing.T) { conditions(t, s, rewind) })
	t.Run("changes", func(t *testing.T) { changes(t, s) })
}

// changes: what someone asked for is recorded with who, and what the relay changes on its own is not.
func changes(t *testing.T, s app.Store) {
	ctx := t.Context()
	set := app.Settings{JoinMode: participation.Open, DisplayName: "R", Summary: "S"}
	if err := s.PutSettings(kerneltest.Asked(ctx, "settings.put"), set); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSettings(kerneltest.Asked(ctx, "settings.put"), app.DefaultSettings); err != nil {
		t.Fatal(err)
	}
	host := "changes.example"
	join(t, s, host, "https://relay.example/actor") // on its own: not recorded
	accepted := stateOf(t, s, host, participation.Accepted)
	if _, err := s.Update(kerneltest.Asked(ctx, "participant.refuse"), host, 0, func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		next := *cur
		next.Approval, next.Delivery = participation.Rejected, ""
		return next, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	tags := filter.Condition{IncludeTags: []string{"go"}}
	if err := ignoreFound(s.SetCondition(kerneltest.Asked(ctx, "participant.condition"), host, tags)); err != nil {
		t.Fatal(err)
	}
	if err := s.AddBlock(kerneltest.Asked(ctx, "block.add"), "bad.example", "spam"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddBlock(kerneltest.Asked(ctx, "block.add"), "bad.example", "abuse"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.BlockList(ctx); err != nil || len(list) != 1 || list[0].Reason != "abuse" || list[0].Created.IsZero() {
		t.Fatalf("%+v %v", list, err)
	}
	if removed, err := s.RemoveBlock(kerneltest.Asked(ctx, "block.remove"), "bad.example"); err != nil || !removed {
		t.Fatal(removed, err)
	}
	if removed, err := s.RemoveBlock(kerneltest.Asked(ctx, "block.remove"), "bad.example"); err != nil || removed {
		t.Fatal(removed, err) // nothing removed, nothing recorded
	}
	kerneltest.Changes(t, app.Module, s.Changes,
		kerneltest.Want{Action: "block.remove", Target: "bad.example", Before: app.Block{Domain: "bad.example", Reason: "abuse"}},
		kerneltest.Want{Action: "block.add", Target: "bad.example", Before: app.Block{Domain: "bad.example", Reason: "spam"},
			After: app.Block{Domain: "bad.example", Reason: "abuse"}},
		kerneltest.Want{Action: "block.add", Target: "bad.example", After: app.Block{Domain: "bad.example", Reason: "spam"}},
		kerneltest.Want{Action: "participant.condition", Target: host, Before: filter.Condition{}, After: tags},
		kerneltest.Want{Action: "participant.refuse", Target: host, Before: accepted, After: stateOf(t, s, host, participation.Rejected)},
		kerneltest.Want{Action: "settings.put", Target: "settings", Before: set, After: app.DefaultSettings},
		kerneltest.Want{Action: "settings.put", Target: "settings", Before: app.DefaultSettings, After: set},
	)
}

func stateOf(t *testing.T, s app.Store, host string, a participation.Approval) app.State {
	t.Helper()
	r, _, err := s.Participant(t.Context(), host)
	if err != nil {
		t.Fatal(err)
	}
	if a != participation.Accepted {
		return app.State{Approval: a}
	}
	return app.State{Approval: a, Delivery: r.Delivery}
}

func settings(t *testing.T, s app.Store) {
	ctx := t.Context()
	got, err := s.Settings(ctx)
	if err != nil || got != app.DefaultSettings {
		t.Fatalf("the default: %+v %v", got, err)
	}
	want := app.Settings{JoinMode: participation.Open, DisplayName: "Relay", Summary: "A relay"}
	if err := s.PutSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Settings(ctx); err != nil || got != want {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.PutSettings(ctx, app.DefaultSettings); err != nil {
		t.Fatal(err)
	}
}

func relay() participation.Relay {
	n := 0
	return participation.Relay{Actor: "https://relay.example/actor", NewID: func() string {
		n++
		return fmt.Sprintf("https://relay.example/activities/%d-%d", time.Now().UnixNano(), n)
	}}
}

func actor(host string) participation.Actor {
	return participation.Actor{ID: "https://" + host + "/actor", Type: "Application", Inbox: "https://" + host + "/actor/inbox", SharedInbox: "https://" + host + "/inbox"}
}

func follow(id, object string) participation.FollowActivity {
	return participation.FollowActivity{ID: id, Object: object, Raw: []byte(`{"id":"` + id + `","type":"Follow"}`)}
}

// join makes host an accepted participant, with the responses due at once.
func join(t *testing.T, s app.Store, host, object string) participation.Participant {
	t.Helper()
	r := relay()
	p, err := s.Update(t.Context(), host, 0, func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		if object == "" {
			object = participation.Public
		}
		return participation.OnFollow(r, cur, actor(host), follow("https://"+host+"/follows/1", object), participation.Open)
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func update(t *testing.T, s app.Store) {
	ctx := t.Context()
	if _, found, err := s.Participant(ctx, "u.example"); err != nil || found {
		t.Fatalf("none: %v %v", found, err)
	}
	// A change that fails keeps nothing.
	boom := errors.New("boom")
	if _, err := s.Update(ctx, "u.example", 0, func(*participation.Participant) (participation.Participant, []participation.Response, error) {
		return participation.Participant{}, nil, boom
	}); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	if _, found, _ := s.Participant(ctx, "u.example"); found {
		t.Fatal("a failed change was kept")
	}
	want := join(t, s, "u.example", "https://relay.example/actor")
	got, found, err := s.Participant(ctx, "u.example")
	if err != nil || !found {
		t.Fatal(err)
	}
	if got.Host != want.Host || got.Method != participation.LitePub || got.Approval != participation.Accepted ||
		got.Delivery != participation.AwaitingAccept || got.FollowBack == nil || got.FollowBack.ID != want.FollowBack.ID ||
		string(got.Follow) != string(want.Follow) || got.Version != want.Version || got.CreatedAt.IsZero() {
		t.Errorf("got %+v\nwant %+v", got.Participant, want)
	}
	// The change sees the participant as kept.
	if _, err := s.Update(ctx, "u.example", 0, func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		if cur == nil || cur.Version != want.Version {
			return participation.Participant{}, nil, fmt.Errorf("the current state: %+v", cur)
		}
		next, rs, err := participation.Refuse(relay(), *cur)
		return next, rs, err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Followers(ctx); err != nil || n != 0 {
		t.Errorf("followers: %d %v", n, err)
	}
	since(t, s)
	list, err := s.Participants(ctx, participation.Rejected)
	if err != nil || len(list) != 1 || list[0].Host != "u.example" {
		t.Errorf("rejected: %+v %v", list, err)
	}
	drain(t, s)
}

// drain removes every response.
func drain(t *testing.T, s app.Store) {
	t.Helper()
	for {
		r, found, err := s.Claim(t.Context(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
		if err := s.Complete(t.Context(), r, false, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func responses(t *testing.T, s app.Store, rewind func(time.Duration)) {
	ctx := t.Context()
	drain(t, s)
	// A LitePub server: an Accept, then a Follow, in that order.
	join(t, s, "a.example", "https://relay.example/actor")
	join(t, s, "b.example", "")
	first, found, err := s.Claim(ctx, time.Minute)
	if err != nil || !found {
		t.Fatalf("%v %v", found, err)
	}
	second, found, err := s.Claim(ctx, time.Minute)
	if err != nil || !found || second.Host == first.Host {
		t.Fatalf("the other server's response: %+v %v %v", second, found, err)
	}
	// The next one of a server waits for the first one of it.
	if r, found, _ := s.Claim(ctx, time.Minute); found {
		t.Fatalf("a response out of turn: %+v", r)
	}
	a := first
	if a.Host != "a.example" {
		a = second
	}
	if a.Kind != participation.Accept || a.Attempts != 1 || a.Created.IsZero() {
		t.Fatalf("%+v", a)
	}
	// A delivered Accept starts the delivery.
	if err := s.Complete(ctx, a, true, ""); err != nil {
		t.Fatal(err)
	}
	p, _, _ := s.Participant(ctx, "a.example")
	if p.Delivery != participation.Delivering || !p.AcceptDelivered {
		t.Errorf("after the Accept: %+v", p.Participant)
	}
	if err := s.Complete(ctx, a, true, ""); !errors.Is(err, app.ErrLeaseLost) {
		t.Errorf("completed twice: %v", err)
	}
	follow, found, err := s.Claim(ctx, time.Minute)
	if err != nil || !found || follow.Host != "a.example" || follow.Kind != participation.Follow {
		t.Fatalf("then the Follow: %+v %v %v", follow, found, err)
	}
	// Put back for later: not due before then.
	if err := s.Retry(ctx, follow, time.Hour, "answered 503"); err != nil {
		t.Fatal(err)
	}
	if r, found, _ := s.Claim(ctx, time.Minute); found && r.Host == "a.example" {
		t.Fatalf("retried before its time: %+v", r)
	}
	// A refused response is kept for the operator to see.
	b := second
	if b.Host != "b.example" {
		b = first
	}
	if err := s.Complete(ctx, b, false, "Accept refused with 403"); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := s.Participant(ctx, "b.example"); p.LastResponseError != "Accept refused with 403" || p.Delivery != participation.AwaitingAccept {
		t.Errorf("%+v", p)
	}
	// A lease that ran out goes to the next claim; the first holder cannot complete it.
	join(t, s, "c.example", "")
	c1, found, err := s.Claim(ctx, 10*time.Minute)
	if err != nil || !found || c1.Host != "c.example" {
		t.Fatalf("%+v %v %v", c1, found, err)
	}
	rewind(11 * time.Minute)
	c2, found, err := s.Claim(ctx, time.Minute)
	if err != nil || !found || c2.ID != c1.ID || c2.Attempts != 2 {
		t.Fatalf("the expired lease: %+v %v %v", c2, found, err)
	}
	if err := s.Complete(ctx, c1, true, ""); !errors.Is(err, app.ErrLeaseLost) {
		t.Errorf("the first holder: %v", err)
	}
	if err := s.Retry(ctx, c1, 0, ""); !errors.Is(err, app.ErrLeaseLost) {
		t.Errorf("the first holder retries: %v", err)
	}
	if err := s.Complete(ctx, c2, true, ""); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Followers(ctx); err != nil || n != 3 {
		t.Errorf("followers: %d %v", n, err)
	}
}

func blocks(t *testing.T, s app.Store) {
	ctx := t.Context()
	for _, d := range []string{"b.example", "a.example"} {
		if err := s.AddBlock(ctx, d, "spam"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddBlock(ctx, "a.example", "again"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Blocks(ctx)
	if err != nil || fmt.Sprint(got) != "[a.example b.example]" {
		t.Fatalf("%v %v", got, err)
	}
	if ok, err := s.RemoveBlock(ctx, "a.example"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _ := s.RemoveBlock(ctx, "a.example"); ok {
		t.Error("removed twice")
	}
	_, _ = s.RemoveBlock(ctx, "b.example")
}

func software(t *testing.T, s app.Store) {
	ctx := t.Context()
	join(t, s, "s.example", "")
	due, err := s.SoftwareDue(ctx, time.Hour, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, h := range due {
		found = found || h == "s.example"
	}
	if !found {
		t.Fatalf("due: %v", due)
	}
	if err := s.SetSoftware(ctx, "s.example", app.Software{Name: "mastodon", Version: "4.7.3"}); err != nil {
		t.Fatal(err)
	}
	due, _ = s.SoftwareDue(ctx, time.Hour, 100)
	for _, h := range due {
		if h == "s.example" {
			t.Fatalf("read just now, and due: %v", due)
		}
	}
	if p, _, _ := s.Participant(ctx, "s.example"); p.Software != (app.Software{Name: "mastodon", Version: "4.7.3"}) {
		t.Errorf("%+v", p.Software)
	}
	drain(t, s)
}

// set puts the delivery of since.example as it is given, keeping the rest.
func set(t *testing.T, s app.Store, approval participation.Approval, d participation.Delivery) app.Record {
	const host = "since.example"
	t.Helper()
	if _, err := s.Update(t.Context(), host, 0, func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		next := *cur
		next.Approval, next.Delivery = approval, d
		return next, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	r, _, err := s.Participant(t.Context(), host)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// since checks when the delivery to a participant started: set once it delivers, kept over pauses, a new
// Follow and the wait for its Accept, and forgotten when it leaves.
func since(t *testing.T, s app.Store) {
	join(t, s, "since.example", "")
	if r := set(t, s, participation.Accepted, participation.AwaitingAccept); !r.DeliveringSince.IsZero() {
		t.Fatalf("before delivering: %v", r.DeliveringSince)
	}
	first := set(t, s, participation.Accepted, participation.Delivering).DeliveringSince
	if first.IsZero() || time.Since(first) > time.Hour || time.Until(first) > time.Hour {
		t.Fatalf("delivering since %v", first)
	}
	for _, d := range []participation.Delivery{participation.PausedOperator, participation.AwaitingAccept, participation.Delivering} {
		if r := set(t, s, participation.Accepted, d); !r.DeliveringSince.Equal(first) {
			t.Fatalf("%s: %v, want %v", d, r.DeliveringSince, first)
		}
	}
	if r := set(t, s, participation.Left, participation.NotDelivering); !r.DeliveringSince.IsZero() {
		t.Fatalf("after leaving: %v", r.DeliveringSince)
	}
	drain(t, s)
}

// conditions checks a participant's own condition, and the moves recorded when it gets or loses one while the
// delivery goes to it.
func conditions(t *testing.T, s app.Store, rewind func(time.Duration)) {
	ctx := t.Context()
	const host = "cond.example"
	if found, err := s.SetCondition(ctx, host, filter.Condition{}); found || err != nil {
		t.Fatal(found, err)
	}
	join(t, s, host, "")
	deliver := func(d participation.Delivery) {
		t.Helper()
		if _, err := s.Update(ctx, host, 0, func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
			next := *cur
			next.Approval, next.Delivery = participation.Accepted, d
			if d == participation.NotDelivering {
				next.Approval = participation.Left
			}
			return next, nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	get := func() app.Record {
		t.Helper()
		r, found, err := s.Participant(ctx, host)
		if err != nil || !found {
			t.Fatal(found, err)
		}
		return r
	}
	tags := filter.Condition{IncludeTags: []string{"go"}, RejectUnlabeled: true}.Normalized()
	// Before the delivery starts, a condition moves nothing.
	deliver(participation.AwaitingAccept)
	if found, err := s.SetCondition(ctx, host, tags); !found || err != nil {
		t.Fatal(found, err)
	}
	if r := get(); fmt.Sprint(r.Condition) != fmt.Sprint(tags) || len(r.Moves) != 0 {
		t.Fatalf("%+v", r)
	}
	// Once it does, getting or losing one is a move; changing one is not.
	deliver(participation.Delivering)
	if err := ignoreFound(s.SetCondition(ctx, host, filter.Condition{})); err != nil {
		t.Fatal(err)
	}
	rewind(2 * time.Minute)
	if err := ignoreFound(s.SetCondition(ctx, host, tags)); err != nil {
		t.Fatal(err)
	}
	rewind(time.Minute)
	if err := ignoreFound(s.SetCondition(ctx, host, filter.Condition{ExcludeLangs: []string{"ja"}})); err != nil {
		t.Fatal(err)
	}
	r := get()
	if r.Condition.ExcludeLangs[0] != "ja" || len(r.Moves) != 2 || r.Moves[0].Conditioned || !r.Moves[1].Conditioned ||
		!r.Moves[0].At.Before(r.Moves[1].At) || r.Moves[0].At.Before(r.DeliveringSince) {
		t.Fatalf("%+v", r)
	}
	all, err := s.Participants(ctx, participation.Accepted)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range all {
		if p.Host == host && len(p.Moves) != 2 {
			t.Fatalf("%+v", p)
		}
	}
	// Old moves are forgotten.
	if err := s.ForgetMoves(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(get().Moves) != 2 {
		t.Fatal("forgot recent moves")
	}
	rewind(2 * time.Hour)
	if err := s.ForgetMoves(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	if r := get(); len(r.Moves) != 0 || r.Condition.Empty() {
		t.Fatalf("%+v", r)
	}
	deliver(participation.NotDelivering)
	drain(t, s)
}

func ignoreFound(_ bool, err error) error { return err }
