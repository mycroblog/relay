// SPDX-License-Identifier: AGPL-3.0-only

package signaturetest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	app "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// Rotation checks a store of the change of the relay's key, on a new database, and a change of keys on it. rewind
// moves back every time that the store holds, as if the duration had passed.
func Rotation(t *testing.T, s app.RotationStore, rewind func(by time.Duration)) {
	ctx := t.Context()
	if st, err := s.KeyState(ctx); err != nil || st != (app.KeyState{}) {
		t.Fatal(st, err)
	}
	keys := []*rsa.PrivateKey{newKey(t), newKey(t), newKey(t)}
	ring := func(ks ...*rsa.PrivateKey) signature.RelayKeys {
		r, err := signature.NewRelayKeys("https://relay.example/actor", ks)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	inboxes := &inboxes{refuse: map[string]bool{"b.example": true}}
	var mu sync.Mutex
	current := ring(keys[0])
	r := &app.Rotation{
		Store: s, Keys: func() signature.RelayKeys { mu.Lock(); defer mu.Unlock(); return current }, Host: "relay.example",
		Actor: func(context.Context) (map[string]any, error) {
			return map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": "https://relay.example/actor", "type": "Application"}, nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	r.Post = &outbound.Sender{Client: inboxes, Schemes: &outbound.MemorySchemes{}, Now: time.Now, Key: r.Key, Other: r.Other}
	use := func(ks ...*rsa.PrivateKey) {
		mu.Lock()
		current = ring(ks...)
		mu.Unlock()
	}
	participants := func(context.Context) (map[string]string, error) {
		return map[string]string{"a.example": "https://a.example/inbox", "b.example": "https://b.example/inbox"}, nil
	}
	start := func() error { return r.Start(ctx, participants) }
	// The first start keeps the key; another start with it changes nothing.
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	first := ring(keys[0]).Current()
	if st, _ := s.KeyState(ctx); st.Current != first.KeyID || st.Previous != "" {
		t.Fatal(st)
	}
	// A new key without the old one among the older: the relay refuses to start.
	use(keys[1])
	if err := start(); !errors.Is(err, app.ErrPreviousKey) || !strings.Contains(err.Error(), first.KeyID) {
		t.Fatal(err)
	}
	// With it: each participant is told in an Update signed with the old key, and switched after the wait.
	use(keys[1], keys[0])
	second := ring(keys[1]).Current()
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.KeyState(ctx); st.Current != second.KeyID || st.Previous != first.KeyID {
		t.Fatal(st)
	}
	if r.Key("a.example").KeyID != first.KeyID || r.Key("new.example").KeyID != second.KeyID {
		t.Fatal("keys per host")
	}
	if o, ok := r.Other("a.example"); !ok || o.KeyID != second.KeyID {
		t.Fatal("the other key")
	}
	// A third key while the change goes on is refused.
	use(keys[2], keys[1], keys[0])
	if err := start(); !errors.Is(err, app.ErrRotating) {
		t.Fatal(err)
	}
	use(keys[1], keys[0])
	if err := r.Once(ctx); err != nil {
		t.Fatal(err)
	}
	got := inboxes.updates("a.example")
	if len(got) != 1 || !strings.Contains(got[0].signature, first.KeyID) || got[0].body["type"] != "Update" ||
		got[0].body["object"].(map[string]any)["id"] != "https://relay.example/actor" {
		t.Fatalf("%+v", got)
	}
	if r.Key("a.example").KeyID != first.KeyID {
		t.Fatal("switched before the wait")
	}
	if err := r.Once(ctx); err != nil || len(inboxes.updates("a.example")) != 1 {
		t.Fatal("sent twice", err)
	}
	rewind(app.SwitchAfter + time.Minute)
	if err := r.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if r.Key("a.example").KeyID != second.KeyID || r.Key("b.example").KeyID != first.KeyID {
		t.Fatal("not switched")
	}
	// The one that refused is tried again later; the operator may end the change.
	if n := len(inboxes.updates("b.example")); n != 2 {
		t.Fatalf("%d tries", n)
	}
	if pending, _ := s.Pending(ctx); len(pending) != 1 || pending[0] != "b.example" {
		t.Fatal(pending)
	}
	// Without the old key, a change that goes on refuses to start too.
	use(keys[1])
	if err := start(); !errors.Is(err, app.ErrPreviousKey) {
		t.Fatal(err)
	}
	use(keys[1], keys[0])
	// Once the last one takes the Update and its wait is over, the change ends by itself.
	inboxes.refuses("b.example", false)
	rewind(3 * time.Hour)
	if err := r.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.KeyState(ctx); st.Previous != first.KeyID {
		t.Fatal("ended before the wait", st)
	}
	rewind(app.SwitchAfter + time.Minute)
	if err := r.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.KeyState(ctx); st.Current != second.KeyID || st.Previous != "" {
		t.Fatal("not ended", st)
	}
	if _, ok := r.Other("b.example"); ok || r.Key("b.example").KeyID != second.KeyID {
		t.Fatal("another key after the change")
	}
	// A change with no participant left, as an older build may leave it, ends at the next look.
	if err := s.Begin(ctx, second.KeyID, first.KeyID, nil); err != nil {
		t.Fatal(err)
	}
	use(keys[1], keys[0])
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if err := r.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.KeyState(ctx); st.Previous != "" {
		t.Fatal("not ended", st)
	}
	// The older key may leave now.
	use(keys[1])
	if err := start(); err != nil {
		t.Fatal(err)
	}
	// The operator may end a change before every participant took the Update.
	inboxes.refuses("a.example", true)
	use(keys[2], keys[1])
	third := ring(keys[2]).Current()
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if err := r.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if r.Key("a.example").KeyID != second.KeyID {
		t.Fatal("switched without the Update")
	}
	if err := r.End(kerneltest.Asked(ctx, "key.end-rotation")); err != nil {
		t.Fatal(err)
	}
	kerneltest.Changes(t, app.Module, s.Changes, kerneltest.Want{Action: "key.end-rotation", Target: "key",
		Before: app.KeyState{Current: third.KeyID, Previous: second.KeyID}, After: app.KeyState{Current: third.KeyID}})
	use(keys[2])
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if r.Key("a.example").KeyID != third.KeyID {
		t.Fatal("not ended")
	}
	if pending, _ := s.Pending(ctx); len(pending) != 0 {
		t.Fatal(pending)
	}
}

func newKey(t *testing.T) *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

type update struct {
	signature string
	body      map[string]any
}

// inboxes take every post, but those of the hosts that refuse.
type inboxes struct {
	mu     sync.Mutex
	refuse map[string]bool
	got    map[string][]update
}

func (in *inboxes) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	var body map[string]any
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return nil, err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.got == nil {
		in.got = map[string][]update{}
	}
	host := r.URL.Hostname()
	in.got[host] = append(in.got[host], update{signature: r.Header.Get("Signature"), body: body})
	if in.refuse[host] {
		return &outbound.Response{Status: http.StatusServiceUnavailable}, nil
	}
	return &outbound.Response{Status: http.StatusAccepted}, nil
}

func (in *inboxes) refuses(host string, refuse bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.refuse[host] = refuse
}

func (in *inboxes) updates(host string) []update {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]update(nil), in.got[host]...)
}
