// SPDX-License-Identifier: AGPL-3.0-only

package intake_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	app "github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// memStore keeps the intake's state in memory, without expiry.
type memStore struct {
	mu       sync.Mutex
	settings app.Settings
	holds    map[string]string // activity: token
	taken    map[string]bool
	marks    map[intake.Mark]string // by kind and URI: the value
	failSettle,
	failClaim error
	released int
}

func newStore() *memStore {
	return &memStore{settings: app.DefaultSettings, holds: map[string]string{}, taken: map[string]bool{}, marks: map[intake.Mark]string{}}
}

func (s *memStore) Settings(context.Context) (app.Settings, error) { return s.settings, nil }
func (s *memStore) PutSettings(_ context.Context, v app.Settings) error {
	s.settings = v
	return nil
}

func (s *memStore) Changes(context.Context, kernel.Changes) ([]kernel.Change, error) { return nil, nil }

func (s *memStore) Claim(_ context.Context, a, token string, _ time.Duration) (app.Claimed, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.failClaim != nil:
		return 0, s.failClaim
	case s.taken[a]:
		return app.Taken, nil
	case s.holds[a] != "":
		return app.Busy, nil
	}
	s.holds[a] = token
	return app.Mine, nil
}

func (s *memStore) Release(_ context.Context, a, token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holds[a] == token {
		delete(s.holds, a)
		s.released++
	}
	return nil
}

func (s *memStore) Settle(_ context.Context, a string, _ time.Duration, marks []intake.Mark) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSettle != nil {
		return s.failSettle
	}
	delete(s.holds, a)
	s.taken[a] = true
	for _, m := range marks {
		if old := s.marks[intake.Mark{Kind: m.Kind, URI: m.URI}]; m.Value == "" {
			m.Value = old
		}
		s.marks[intake.Mark{Kind: m.Kind, URI: m.URI}] = m.Value
	}
	return nil
}

func (s *memStore) Known(_ context.Context, post, author string) (intake.Known, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	has := func(k intake.MarkKind, uri string) bool { _, ok := s.marks[intake.Mark{Kind: k, URI: uri}]; return ok }
	return intake.Known{
		PostDeleted: has(intake.DeletedPost, post), Relayed: has(intake.RelayedPost, post),
		Create: s.marks[intake.Mark{Kind: intake.RelayedPost, URI: post}], AuthorDeleted: has(intake.DeletedAuthor, author),
	}, nil
}

func (s *memStore) Sweep(context.Context, int) (int, error) { return 0, nil }

// memLog keeps the records in memory.
type memLog struct {
	recordlog.Log
	mu      sync.Mutex
	records []kernel.Record
	tails   map[int]int64
	fail    error
	size    int64
}

func (l *memLog) Append(_ context.Context, rs []kernel.Record) ([]kernel.Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		return nil, l.fail
	}
	if l.tails == nil {
		l.tails = map[int]int64{}
	}
	out := make([]kernel.Record, len(rs))
	for i, r := range rs {
		l.tails[r.Partition]++
		r.Position, r.Received = l.tails[r.Partition], time.Now()
		l.size += r.Size()
		l.records = append(l.records, r)
		out[i] = r
	}
	return out, nil
}

func (l *memLog) Size(context.Context) (int64, error) { return l.size, nil }

const (
	public = "https://www.w3.org/ns/activitystreams#Public"
	alice  = "https://a.example/users/alice"
)

var from = intake.Sender{Host: "a.example", ServerActor: "https://a.example/actor"}

func activity(t *testing.T, v map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func create(t *testing.T, n string, extra map[string]any) []byte {
	obj := map[string]any{"id": "https://a.example/notes/" + n, "type": "Note", "attributedTo": alice, "content": "hi"}
	for k, v := range extra {
		obj[k] = v
	}
	return activity(t, map[string]any{"id": "https://a.example/notes/" + n + "/activity", "type": "Create", "actor": alice, "to": public, "object": obj})
}

func service(s *memStore, l *memLog) (*app.Service, *int) {
	woken := 0
	return &app.Service{
		Store: s, Log: l, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Authors: func(context.Context, []byte, string) kernel.Signatures {
			return kernel.Signatures{LD: kernel.Valid, Proof: kernel.Absent}
		},
		Blocked: func(_ context.Context, host string) (bool, error) { return host == "blocked.example", nil },
		Wake:    func() { woken++ },
	}, &woken
}

func TestTake(t *testing.T) {
	s, l := newStore(), &memLog{}
	svc, woken := service(s, l)
	ctx := t.Context()
	body := create(t, "1", nil)
	out, err := svc.Take(ctx, body, from)
	if err != nil || out.Drop != "" || out.Duplicate {
		t.Fatal(out, err)
	}
	r := out.Record
	if r.Kind != kernel.Create || r.Position != 1 || r.ID == "" || r.Signatures.LD != kernel.Valid || string(r.Body) != string(body) ||
		r.Sender != "a.example" || r.Visibility != kernel.Public || *woken != 1 {
		t.Fatalf("%+v", r)
	}
	if out, err := svc.Take(ctx, body, from); err != nil || !out.Duplicate {
		t.Fatal(out, err)
	}
	if len(l.records) != 1 {
		t.Fatal(len(l.records))
	}

	// A boost of the post is marked as relayed before.
	boost := activity(t, map[string]any{"id": alice + "/boosts/1", "type": "Announce", "actor": alice, "to": public, "object": "https://a.example/notes/1"})
	if out, err := svc.Take(ctx, boost, from); err != nil || !out.Record.Relayed {
		t.Fatal(out, err)
	}

	// After the post's Delete, a late Create of it is dropped (ADR-0011 §3).
	del := activity(t, map[string]any{"id": "https://a.example/notes/2#delete", "type": "Delete", "actor": alice, "object": "https://a.example/notes/2"})
	if out, err := svc.Take(ctx, del, from); err != nil || out.Record.Kind != kernel.Delete {
		t.Fatal(out, err)
	}
	if out, err := svc.Take(ctx, create(t, "2", nil), from); err != nil || out.Drop != intake.Overtaken {
		t.Fatal(out, err)
	}
	// So is an edit, once the account is deleted.
	gone := activity(t, map[string]any{"id": alice + "#delete", "type": "Delete", "actor": alice, "object": alice})
	if _, err := svc.Take(ctx, gone, from); err != nil {
		t.Fatal(err)
	}
	edit := activity(t, map[string]any{"id": "https://a.example/notes/3#update", "type": "Update", "actor": alice, "to": public,
		"object": map[string]any{"id": "https://a.example/notes/3", "type": "Note", "attributedTo": alice}})
	if out, err := svc.Take(ctx, edit, from); err != nil || out.Drop != intake.Overtaken {
		t.Fatal(out, err)
	}
	// A dropped activity is remembered: its next try is a duplicate.
	if out, err := svc.Take(ctx, edit, from); err != nil || !out.Duplicate {
		t.Fatal(out, err)
	}
	if len(l.records) != 4 {
		t.Fatal(len(l.records))
	}
}

func TestTakeDrops(t *testing.T) {
	s, l := newStore(), &memLog{}
	svc, _ := service(s, l)
	ctx := t.Context()
	private := activity(t, map[string]any{"id": "https://a.example/n/9/activity", "type": "Create", "actor": alice, "to": alice + "/followers",
		"object": map[string]any{"id": "https://a.example/n/9", "type": "Note"}})
	if out, err := svc.Take(ctx, private, from); err != nil || out.Drop != intake.NotPublic {
		t.Fatal(out, err)
	}
	boost := activity(t, map[string]any{"id": alice + "/boosts/2", "type": "Announce", "actor": alice, "to": public, "object": "https://blocked.example/n/1"})
	if out, err := svc.Take(ctx, boost, from); err != nil || out.Drop != intake.Blocked {
		t.Fatal(out, err)
	}
	// The settings are kept for a while: the new condition holds for a new service.
	s.settings.Condition = filter.Condition{IncludeTags: []string{"relay"}}.Normalized()
	if out, err := svc.Take(ctx, create(t, "4", nil), from); err != nil || out.Drop != "" {
		t.Fatal(out, err)
	}
	svc2, _ := service(s, l)
	if out, err := svc2.Take(ctx, create(t, "6", nil), from); err != nil || out.Drop != intake.Condition {
		t.Fatal(out, err)
	}
	tagged := create(t, "5", map[string]any{"tag": []any{map[string]any{"type": "Hashtag", "name": "#Relay"}}})
	if out, err := svc2.Take(ctx, tagged, from); err != nil || out.Drop != "" {
		t.Fatal(out, err)
	}
	if _, _, err := intake.Classify([]byte(`{}`), from); !errors.Is(err, intake.ErrMalformed) {
		t.Fatal(err)
	}
	long := create(t, strings.Repeat("7", intake.MaxURI), nil)
	if _, _, err := intake.Classify(long, from); !errors.Is(err, intake.ErrMalformed) {
		t.Fatal(err)
	}
	if _, err := svc.Take(ctx, []byte(`{"type":"Create"}`), from); !errors.Is(err, intake.ErrMalformed) {
		t.Fatal(err)
	}
	if len(l.records) != 2 {
		t.Fatal(len(l.records))
	}
}

func TestTakeRefusals(t *testing.T) {
	s, l := newStore(), &memLog{}
	svc, _ := service(s, l)
	ctx := t.Context()

	// Another request holds the same activity.
	s.holds["https://a.example/notes/1/activity"] = "other"
	if _, err := svc.Take(ctx, create(t, "1", nil), from); !errors.Is(err, app.ErrBusy) {
		t.Fatal(err)
	}
	delete(s.holds, "https://a.example/notes/1/activity")

	// The log fails: the hold is released for the next try.
	l.fail = errors.New("log down")
	if _, err := svc.Take(ctx, create(t, "1", nil), from); !errors.Is(err, l.fail) || s.released != 1 || len(s.holds) != 0 {
		t.Fatal(err, s.released)
	}
	l.fail = nil

	// The log reached the operator's limit.
	s.settings.LogLimit = 1
	l.size = 1
	svc, _ = service(s, l)
	if _, err := svc.Take(ctx, create(t, "1", nil), from); !errors.Is(err, app.ErrFull) || s.released != 2 {
		t.Fatal(err)
	}
	s.settings.LogLimit = 0
	svc, woken := service(s, l)

	// The store fails before the claim.
	s.failClaim = errors.New("db down")
	if _, err := svc.Take(ctx, create(t, "1", nil), from); !errors.Is(err, s.failClaim) {
		t.Fatal(err)
	}
	s.failClaim = nil

	// Settling fails after the append: the record is in the log, and the sender gets a success.
	s.failSettle = errors.New("db down")
	out, err := svc.Take(ctx, create(t, "1", nil), from)
	if err != nil || out.Record.Position != 1 || *woken != 1 {
		t.Fatal(out, err)
	}
}
