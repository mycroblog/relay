// SPDX-License-Identifier: AGPL-3.0-only

package signature_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	app "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/signature"
)

type memStore struct {
	mu   sync.Mutex
	keys map[string]app.StoredKey
}

func (m *memStore) RemoteKey(_ context.Context, id string) (app.StoredKey, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[id]
	return k, ok, nil
}

func (m *memStore) PutRemoteKey(_ context.Context, k app.StoredKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys == nil {
		m.keys = map[string]app.StoredKey{}
	}
	m.keys[k.ID] = k
	return nil
}

// docs serves documents by URL, and counts the fetches.
type docs struct {
	mu      sync.Mutex
	byURL   map[string][]byte
	fetches atomic.Int32
	gate    chan struct{} // when set, each fetch waits for it
}

func (d *docs) set(u string, v any) {
	b, _ := json.Marshal(v)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.byURL == nil {
		d.byURL = map[string][]byte{}
	}
	d.byURL[u] = b
}

func (d *docs) Fetch(_ context.Context, u string) (outbound.Document, error) {
	d.fetches.Add(1)
	if d.gate != nil {
		<-d.gate
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.byURL[u]
	if !ok {
		return outbound.Document{}, &outbound.StatusError{Status: http.StatusGone}
	}
	return outbound.Document{ID: u, Body: b}, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

const actor = "https://peer.example/users/alice"

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func actorDoc(t *testing.T, keyID string, k *rsa.PrivateKey) map[string]any {
	t.Helper()
	p, err := signature.PublicKeyPEM(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"id": actor, "type": "Person", "publicKey": map[string]string{"id": keyID, "owner": actor, "publicKeyPem": p}}
}

func signedRequest(t *testing.T, keyID string, k *rsa.PrivateKey, at time.Time) signature.Request {
	t.Helper()
	body := []byte(`{"type":"Follow"}`)
	u, _ := url.Parse("https://relay.example/inbox")
	h, err := signature.Sign(signature.Outgoing{Method: http.MethodPost, URL: u, Body: body, Now: at}, signature.Signer{KeyID: keyID, Key: k}, signature.Cavage)
	if err != nil {
		t.Fatal(err)
	}
	return signature.Request{Method: http.MethodPost, Target: "/inbox", Host: "relay.example", Header: h, Body: body}
}

func allow(context.Context, string) error { return nil }

func setup() (*app.Keys, *memStore, *docs, *clock) {
	s, d := &memStore{}, &docs{}
	c := &clock{t: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	return &app.Keys{Store: s, Fetch: d, Now: c.now}, s, d, c
}

func TestVerifyRequest(t *testing.T) {
	keys, store, d, c := setup()
	keyID := actor + "#main-key"
	k := newKey(t)
	d.set(actor, actorDoc(t, keyID, k))

	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), nil); !errors.Is(err, app.ErrUnknownKey) {
		t.Fatalf("without a permit: %v", err)
	}
	refuse := func(context.Context, string) error { return errors.New("over the limit") }
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), refuse); !errors.Is(err, app.ErrUnknownKey) {
		t.Fatalf("refused: %v", err)
	}
	v, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), allow)
	if err != nil || v.Owner != actor || v.KeyID != keyID || v.Scheme != signature.Cavage {
		t.Fatalf("%+v %v", v, err)
	}
	if _, found, _ := store.RemoteKey(t.Context(), keyID); !found {
		t.Fatal("the key is not kept")
	}
	// Kept: no fetch, and no permit needed.
	before := d.fetches.Load()
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), nil); err != nil || d.fetches.Load() != before {
		t.Fatalf("a kept key: %v, %d fetches", err, d.fetches.Load()-before)
	}
	// Another key under the same ID: fetched again once it is old enough.
	k2 := newKey(t)
	d.set(actor, actorDoc(t, keyID, k2))
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k2, c.t), nil); !errors.Is(err, signature.ErrMismatch) {
		t.Fatalf("just fetched: %v", err)
	}
	c.t = c.t.Add(app.RefetchAfter)
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k2, c.t), nil); err != nil {
		t.Fatalf("fetched again: %v", err)
	}
	// A forged signature fetches again and still fails.
	c.t = c.t.Add(app.RefetchAfter)
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, newKey(t), c.t), nil); !errors.Is(err, signature.ErrMismatch) {
		t.Fatalf("forged: %v", err)
	}
}

// A deleted account's Delete arrives after its actor is gone: the kept key verifies it (FR-303).
func TestKeptKeyOutlivesItsActor(t *testing.T) {
	keys, store, d, c := setup()
	keyID := actor + "#main-key"
	k := newKey(t)
	d.set(actor, actorDoc(t, keyID, k))
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), allow); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	delete(d.byURL, actor)
	d.mu.Unlock()
	c.t = c.t.Add(time.Hour)
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), allow); err != nil {
		t.Fatalf("the Delete: %v", err)
	}
	// A signature that fails tries to fetch, fails to, and keeps the key.
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, newKey(t), c.t), allow); !errors.Is(err, signature.ErrMismatch) {
		t.Fatal(err)
	}
	if _, found, _ := store.RemoteKey(t.Context(), keyID); !found {
		t.Fatal("the key was dropped")
	}
}

func TestKeyAloneIsConfirmedByItsOwner(t *testing.T) {
	keys, _, d, c := setup()
	keyID := actor + "/main-key"
	k := newKey(t)
	p, _ := signature.PublicKeyPEM(&k.PublicKey)
	d.set(keyID, map[string]string{"id": keyID, "type": "Key", "owner": actor, "publicKeyPem": p})
	// The owner does not list the key.
	d.set(actor, map[string]any{"id": actor, "type": "Person"})
	if _, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), allow); err == nil {
		t.Fatal("a key that its owner does not list")
	}
	d.set(actor, actorDoc(t, keyID, k))
	if v, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), allow); err != nil || v.Owner != actor {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestConcurrentFetchesBecomeOne(t *testing.T) { synctest.Test(t, concurrentFetches) }

func concurrentFetches(t *testing.T) {
	keys, _, d, c := setup()
	keyID := actor + "#main-key"
	k := newKey(t)
	d.set(actor, actorDoc(t, keyID, k))
	d.gate = make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			_, err := keys.VerifyRequest(t.Context(), signedRequest(t, keyID, k, c.t), allow)
			errs <- err
		})
	}
	synctest.Wait() // one fetches, and the others wait for it
	close(d.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if n := d.fetches.Load(); n != 1 {
		t.Errorf("%d fetches", n)
	}
}

// The linked data signature of a post that Misskey signed, captured by the interoperability stack.
func TestVerifyAuthor(t *testing.T) {
	raw, err := os.ReadFile("../../domain/signature/testdata/misskey-create.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		KeyID    string          `json:"keyId"`
		PEM      string          `json:"publicKeyPem"`
		Activity json.RawMessage `json:"activity"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	var a struct {
		Actor string `json:"actor"`
	}
	_ = json.Unmarshal(f.Activity, &a)
	keys, _, d, _ := setup()
	keys.Now = time.Now
	d.set(signature.DocumentURL(f.KeyID), map[string]any{"id": a.Actor, "publicKey": map[string]string{"id": f.KeyID, "owner": a.Actor, "publicKeyPem": f.PEM}})

	got := keys.VerifyAuthor(t.Context(), f.Activity, allow)
	if got.LD != signature.Valid || got.Proof != signature.Absent || !got.Valid() {
		t.Errorf("%+v", got)
	}
	// Unknown key that may not be fetched: unverifiable, not invalid.
	keys2, _, _, _ := setup()
	keys2.Now = time.Now
	if got := keys2.VerifyAuthor(t.Context(), f.Activity, nil); got.LD != signature.Unverifiable {
		t.Errorf("an unknown key: %+v", got)
	}
	// The key of another actor.
	var doc map[string]any
	_ = json.Unmarshal(f.Activity, &doc)
	doc["actor"] = "https://misskey.test/users/someone-else"
	other, _ := json.Marshal(doc)
	if got := keys.VerifyAuthor(t.Context(), other, allow); got.LD != signature.Invalid {
		t.Errorf("another actor's key: %+v", got)
	}
}

func TestCheckSigner(t *testing.T) {
	v := app.Verified{Owner: "https://gts.example/users/gts.example"}
	if err := app.CheckSigner(v, "https://gts.example/users/alice"); err != nil {
		t.Errorf("the same host: %v", err)
	}
	if err := app.CheckSigner(v, "https://other.example/users/alice"); !errors.Is(err, app.ErrSignerHost) {
		t.Errorf("another host: %v", err)
	}
}
