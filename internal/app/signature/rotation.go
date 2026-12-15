// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// The pace of a change of the relay's key. Provisional until phase 9.
const (
	// SwitchAfter is how long after the Update reached a participant the relay signs for it with the new key:
	// Misskey takes an activity with 202 and works on it after (ADR-0005 §5).
	SwitchAfter = time.Minute
	// RotationEvery is how often the change is looked at, and the participants still on the old key read again.
	RotationEvery = 10 * time.Second
	firstRetry    = time.Minute
	lastRetry     = time.Hour
	rotationBatch = 32
)

// KeyState is what the relay keeps of its own key: the one in use when it last started, and the one it is changing
// from, while a change goes on.
type KeyState struct {
	Current  string `json:"current"`
	Previous string `json:"previous,omitempty"`
}

// Module is the module's name in the record of changes.
const Module = "signature"

// Switch is a participant still on the old key.
type Switch struct {
	Host     string
	Inbox    string
	Sent     bool // the Update reached it: it is switched when its time comes
	Attempts int
}

// RotationStore keeps the change of the relay's key (ADR-0005 §5).
type RotationStore interface {
	KeyState(ctx context.Context) (KeyState, error)
	// Begin records the key in use and the one it changes from, with the participants to switch.
	Begin(ctx context.Context, current, previous string, hosts map[string]string) error
	// PutCurrent records the key in use, and that no change goes on. It records the change, in its transaction,
	// when someone asked for it under the context (ADR-0009 §6).
	PutCurrent(ctx context.Context, current string) error
	// Changes returns a page of the changes recorded, newest first.
	Changes(ctx context.Context, q kernel.Changes) ([]kernel.Change, error)
	// Pending returns the participants still on the old key.
	Pending(ctx context.Context) ([]string, error)
	// Due claims the participants whose Update is to send, or whose switch has come, for hold.
	Due(ctx context.Context, limit int, hold time.Duration) ([]Switch, error)
	// Sent records that the Update reached a participant: it is switched after the wait.
	Sent(ctx context.Context, host string, wait time.Duration) error
	// Retry puts the Update to a participant off for the wait.
	Retry(ctx context.Context, host string, wait time.Duration, reason string) error
	// Switched records that a participant is on the new key.
	Switched(ctx context.Context, host string) error
}

// ErrPreviousKey means that the relay's key changed, but the key it changes from is not among the older keys: the
// Update that tells the participants of the new key cannot be signed (ADR-0005 §6).
var ErrPreviousKey = errors.New("the previous key of the relay is not among its keys")

// ErrRotating means that the key changed again while a change goes on.
var ErrRotating = errors.New("the relay's key changed while a change of keys goes on")

// Rotation changes the relay's key: it tells each participant of the new key in an Update signed with the old one,
// and signs for it with the new one once the Update had time to be taken (ADR-0005 §5).
type Rotation struct {
	Store RotationStore
	Keys  func() signature.RelayKeys
	// Post sends activities, signed with the key that Key gives for the host.
	Post interface {
		Post(ctx context.Context, inbox string, body []byte) (*outbound.Response, error)
	}
	// Actor returns the relay's actor document as it is served.
	Actor  func(ctx context.Context) (map[string]any, error)
	Host   string
	Logger *slog.Logger

	mu       sync.RWMutex
	previous signature.Signer
	pending  map[string]bool
}

// Start looks at the key the relay starts with. A new key begins a change from the one before, which must be
// among the older keys; the participants are those that take the delivery, by host with their inboxes.
func (r *Rotation) Start(ctx context.Context, participants func(ctx context.Context) (map[string]string, error)) error {
	st, err := r.Store.KeyState(ctx)
	if err != nil {
		return err
	}
	keys := r.Keys()
	current := keys.Current().KeyID
	switch {
	case st.Current == "":
		return r.Store.PutCurrent(ctx, current)
	case st.Current == current && st.Previous == "":
		if len(keys.Older()) > 0 {
			r.Logger.WarnContext(ctx, "no change of keys goes on: the older keys can be removed from the key source", "older", len(keys.Older()))
		}
		return nil
	case st.Current == current:
		if _, ok := keys.ByID(st.Previous); !ok {
			return previousMissing(st.Previous)
		}
		r.Logger.InfoContext(ctx, "a change of keys goes on", "from", st.Previous, "to", current)
		return r.Refresh(ctx)
	case st.Previous != "":
		return fmt.Errorf("%w: from %s to %s, and now %s; put %s back first, or end the change with `relay keys end-rotation`",
			ErrRotating, st.Previous, st.Current, current, st.Current)
	}
	if _, ok := keys.ByID(st.Current); !ok {
		return previousMissing(st.Current)
	}
	hosts, err := participants(ctx)
	if err != nil {
		return err
	}
	if err := r.Store.Begin(ctx, current, st.Current, hosts); err != nil {
		return err
	}
	r.Logger.InfoContext(ctx, "a change of keys begins", "from", st.Current, "to", current, "participants", len(hosts))
	return r.Refresh(ctx)
}

func previousMissing(id string) error {
	return fmt.Errorf("%w: the key in use when the relay last ran was %s; put its PEM after the new one in the key source, "+
		"or end the change with `relay keys end-rotation` (participants that verify with the old key refuse the "+
		"relay until they fetch its actor again)", ErrPreviousKey, id)
}

// State returns the relay's key and the change of keys that goes on, with the participants still on the previous
// one.
func (r *Rotation) State(ctx context.Context) (KeyState, []string, error) {
	st, err := r.Store.KeyState(ctx)
	if err != nil {
		return KeyState{}, nil, err
	}
	if st.Current == "" {
		st.Current = r.Keys().Current().KeyID
	}
	if st.Previous == "" {
		return st, []string{}, nil
	}
	pending, err := r.Store.Pending(ctx)
	return st, pending, err
}

// End ends a change of keys: every participant is on the key in use from now (ADR-0005 §5).
func (r *Rotation) End(ctx context.Context) error {
	st, err := r.Store.KeyState(ctx)
	if err != nil {
		return err
	}
	if st.Previous == "" {
		return nil // none goes on
	}
	if err := r.Store.PutCurrent(kernel.Doing(ctx, "key.end-rotation"), r.Keys().Current().KeyID); err != nil {
		return err
	}
	return r.Refresh(ctx)
}

// Refresh reads again which participants are on the old key.
func (r *Rotation) Refresh(ctx context.Context) error {
	st, err := r.Store.KeyState(ctx)
	if err != nil {
		return err
	}
	var previous signature.Signer
	pending := map[string]bool{}
	if st.Previous != "" {
		var ok bool
		if previous, ok = r.Keys().ByID(st.Previous); !ok {
			return previousMissing(st.Previous)
		}
		hosts, err := r.Store.Pending(ctx)
		if err != nil {
			return err
		}
		for _, h := range hosts {
			pending[h] = true
		}
	}
	r.mu.Lock()
	r.previous, r.pending = previous, pending
	r.mu.Unlock()
	return nil
}

// Key returns the key to sign with for a host: the old one until the host is switched.
func (r *Rotation) Key(host string) signature.Signer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.pending[host] {
		return r.previous
	}
	return r.Keys().Current()
}

// Other returns the key that Key does not give for a host, while a change goes on: a participant that refuses
// one is tried with the other (ADR-0005 §5).
func (r *Rotation) Other(host string) (signature.Signer, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.previous.Key == nil {
		return signature.Signer{}, false
	}
	if r.pending[host] {
		return r.Keys().Current(), true
	}
	return r.previous, true
}

// Run goes on with the change until ctx ends.
func (r *Rotation) Run(ctx context.Context) {
	t := time.NewTicker(RotationEvery)
	defer t.Stop()
	for {
		if err := r.Once(ctx); err != nil && ctx.Err() == nil {
			r.Logger.ErrorContext(ctx, "changing keys", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once sends the Updates whose time has come, and switches the participants whose wait is over.
func (r *Rotation) Once(ctx context.Context) error {
	if err := r.Refresh(ctx); err != nil {
		return err
	}
	r.mu.RLock()
	going := r.previous.Key != nil
	r.mu.RUnlock()
	if !going {
		return nil
	}
	due, err := r.Store.Due(ctx, rotationBatch, 2*time.Minute)
	if err != nil {
		return err
	}
	for _, s := range due {
		if err := r.step(ctx, s); err != nil {
			return err
		}
	}
	pending, err := r.Store.Pending(ctx)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		// Every participant is on the new key: the change is over (ADR-0005 §5).
		if err := r.Store.PutCurrent(ctx, r.Keys().Current().KeyID); err != nil {
			return err
		}
		r.Logger.InfoContext(ctx, "every participant is on the new key: the older keys can be removed from the key source")
	}
	return r.Refresh(ctx)
}

func (r *Rotation) step(ctx context.Context, s Switch) error {
	log := r.Logger.With("host", s.Host)
	if s.Sent {
		log.InfoContext(ctx, "participant switched to the new key")
		return r.Store.Switched(ctx, s.Host)
	}
	body, err := r.update(ctx)
	if err != nil {
		return err
	}
	res, err := r.Post.Post(ctx, s.Inbox, body)
	var why string
	switch {
	case err == nil && res.Status/100 == 2:
		log.InfoContext(ctx, "the new key told", "status", res.Status)
		return r.Store.Sent(ctx, s.Host, SwitchAfter)
	case err != nil:
		why = err.Error()
	default:
		why = fmt.Sprintf("status %d: %s", res.Status, res.Snippet())
	}
	wait := firstRetry
	for i := 1; i < s.Attempts && wait < lastRetry; i++ {
		wait *= 2
	}
	log.WarnContext(ctx, "telling the new key failed", "reason", why, "attempt", s.Attempts)
	return r.Store.Retry(ctx, s.Host, min(wait, lastRetry), why)
}

// update is the relay's Update of its actor, with the new key.
func (r *Rotation) update(ctx context.Context) ([]byte, error) {
	actor, err := r.Actor(ctx)
	if err != nil {
		return nil, err
	}
	id, _ := actor["id"].(string)
	return json.Marshal(map[string]any{
		"@context": actor["@context"],
		"id":       "https://" + r.Host + "/activities/" + rand.Text(),
		"type":     "Update",
		"actor":    id,
		"to":       []string{"https://www.w3.org/ns/activitystreams#Public"},
		"object":   actor,
	})
}
