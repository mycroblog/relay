// SPDX-License-Identifier: AGPL-3.0-only

// Package signaturetest is the contract test of the signature module's store: every adapter runs it.
package signaturetest

import (
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	app "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// Store checks an empty store.
func Store(t *testing.T, s app.Store) {
	ctx := t.Context()
	if _, found, err := s.RemoteKey(ctx, "https://a.example/actor#main-key"); err != nil || found {
		t.Fatalf("an empty store: %v %v", found, err)
	}
	at := time.Date(2026, 12, 13, 1, 2, 3, 456_000_000, time.UTC)
	k := app.StoredKey{
		PublicKey: signature.PublicKey{ID: "https://a.example/actor#main-key", Owner: "https://a.example/actor", Material: "-----BEGIN PUBLIC KEY-----\nA\n-----END PUBLIC KEY-----\n", Format: signature.PEM},
		FetchedAt: at,
	}
	if err := s.PutRemoteKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.RemoteKey(ctx, k.ID)
	if err != nil || !found || got != k {
		t.Fatalf("got %+v %v %v, want %+v", got, found, err, k)
	}
	// A key fetched again replaces the one kept.
	k2 := k
	k2.Material, k2.FetchedAt = "zKey", at.Add(time.Hour)
	k2.Format = signature.Multikey
	if err := s.PutRemoteKey(ctx, k2); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.RemoteKey(ctx, k.ID); got != k2 {
		t.Errorf("replaced: %+v", got)
	}
	// Times in another zone come back in UTC.
	k3 := k
	k3.ID = "https://a.example/actor#other"
	k3.FetchedAt = time.Date(2026, 12, 13, 10, 2, 3, 456_000_000, time.FixedZone("JST", 9*3600))
	if err := s.PutRemoteKey(ctx, k3); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.RemoteKey(ctx, k3.ID); !got.FetchedAt.Equal(at) || got.FetchedAt.Location() != time.UTC {
		t.Errorf("the time: %v", got.FetchedAt)
	}
}

// Schemes checks the memory of the forms of signature, on an empty store.
func Schemes(t *testing.T, s outbound.Schemes) {
	ctx := t.Context()
	if v, err := s.Scheme(ctx, "a.example"); err != nil || v != signature.Cavage {
		t.Fatalf("an unknown host: %v %v", v, err)
	}
	for _, v := range []signature.Scheme{signature.RFC9421, signature.Cavage, signature.RFC9421} {
		if err := s.Remember(ctx, "a.example", v); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Scheme(ctx, "a.example"); err != nil || got != v {
			t.Fatalf("%v %v, want %v", got, err, v)
		}
	}
	if v, _ := s.Scheme(ctx, "b.example"); v != signature.Cavage {
		t.Errorf("another host: %v", v)
	}
}
