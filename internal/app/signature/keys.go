// SPDX-License-Identifier: AGPL-3.0-only

// Package signature holds the procedures of the signature module (ADR-0005): finding the keys of other servers
// and keeping them, and verifying the signatures of requests and of authors.
package signature

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// StoredKey is a key as the store keeps it.
type StoredKey struct {
	signature.PublicKey
	FetchedAt time.Time
}

// Store keeps the keys of other servers. A key is never removed because it cannot be fetched again (ADR-0005
// §2).
type Store interface {
	// RemoteKey returns the key with the ID; found is false when there is none.
	RemoteKey(ctx context.Context, id string) (k StoredKey, found bool, err error)
	// PutRemoteKey keeps the key, replacing the one with its ID.
	PutRemoteKey(ctx context.Context, k StoredKey) error
}

// Fetcher gets ActivityPub documents.
type Fetcher interface {
	Fetch(ctx context.Context, url string) (outbound.Document, error)
}

// Permit decides whether a key that the relay does not have may be fetched: the relay fetches the keys of
// participants and of the senders of Follow and Undo only, within limits (ADR-0005 §2). It returns an error to
// refuse.
type Permit func(ctx context.Context, keyID string) error

// ErrUnknownKey means that the relay does not have the key and may not fetch it.
var ErrUnknownKey = errors.New("the key is not known")

// RefetchAfter is how long a key is trusted before a failed verification fetches it again. Provisional until
// phase 9 (project/plan/implementation.md).
const RefetchAfter = time.Minute

// Keys finds the keys of other servers.
type Keys struct {
	Store Store
	Fetch Fetcher
	Now   func() time.Time

	flights flights
}

// Key returns the key with the ID: the one kept, or, when none is kept and permit allows, the one its owner
// publishes.
func (k *Keys) Key(ctx context.Context, id string, permit Permit) (StoredKey, error) {
	kept, found, err := k.Store.RemoteKey(ctx, id)
	if err != nil {
		return StoredKey{}, err
	}
	if found {
		return kept, nil
	}
	if permit == nil {
		return StoredKey{}, ErrUnknownKey
	}
	if err := permit(ctx, id); err != nil {
		return StoredKey{}, fmt.Errorf("%w: %w", ErrUnknownKey, err)
	}
	return k.fetch(ctx, id)
}

// Refetch fetches a kept key again, when it was fetched long enough ago, and returns the key that holds now. A
// key that cannot be fetched again stays as it was (ADR-0005 §2). changed is true when the key is not the one
// given.
func (k *Keys) Refetch(ctx context.Context, kept StoredKey) (now StoredKey, changed bool, err error) {
	if k.Now().Sub(kept.FetchedAt) < RefetchAfter {
		return kept, false, nil
	}
	fresh, err := k.fetch(ctx, kept.ID)
	if err != nil {
		return kept, false, err
	}
	return fresh, fresh.Material != kept.Material || fresh.Owner != kept.Owner, nil
}

// fetch gets the key from its owner and keeps it. Concurrent fetches of one key become one (ADR-0005 §2).
func (k *Keys) fetch(ctx context.Context, id string) (StoredKey, error) {
	return k.flights.do(id, func() (StoredKey, error) {
		doc, err := k.Fetch.Fetch(ctx, signature.DocumentURL(id))
		if err != nil {
			return StoredKey{}, err
		}
		found, err := signature.FindKey(doc.Body, id)
		if err != nil {
			return StoredKey{}, err
		}
		key := found.PublicKey
		if !found.Confirmed {
			owner, err := k.Fetch.Fetch(ctx, key.Owner)
			if err != nil {
				return StoredKey{}, fmt.Errorf("the owner of %s: %w", id, err)
			}
			if key, err = signature.ConfirmKey(owner.Body, key); err != nil {
				return StoredKey{}, err
			}
		}
		s := StoredKey{PublicKey: key, FetchedAt: k.Now()}
		if err := k.Store.PutRemoteKey(ctx, s); err != nil {
			return StoredKey{}, err
		}
		return s, nil
	})
}

// Host is the host of a URI, in lower case; empty when it has none.
func Host(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// flights makes concurrent calls with one key into one.
type flights struct {
	mu sync.Mutex
	m  map[string]*flight
}

type flight struct {
	done chan struct{}
	key  StoredKey
	err  error
}

func (f *flights) do(id string, fn func() (StoredKey, error)) (StoredKey, error) {
	f.mu.Lock()
	if f.m == nil {
		f.m = map[string]*flight{}
	}
	if c, ok := f.m[id]; ok {
		f.mu.Unlock()
		<-c.done
		return c.key, c.err
	}
	c := &flight{done: make(chan struct{})}
	f.m[id] = c
	f.mu.Unlock()
	c.key, c.err = fn()
	f.mu.Lock()
	delete(f.m, id)
	f.mu.Unlock()
	close(c.done)
	return c.key, c.err
}
