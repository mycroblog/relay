// SPDX-License-Identifier: AGPL-3.0-only

package activitypub_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/limits"
	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/participation"
	"github.com/mycroblog/relay/internal/app/recordlog"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/kernel"
	domain "github.com/mycroblog/relay/internal/domain/participation"
	"github.com/mycroblog/relay/internal/domain/signature"
	"github.com/mycroblog/relay/internal/interface/activitypub"
)

// peer is another server: its actor document and key.
type peer struct {
	host  string
	typ   string
	key   *rsa.PrivateKey
	actor string
}

func newPeer(t *testing.T, host, typ string) *peer {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &peer{host: host, typ: typ, key: k, actor: "https://" + host + "/actor"}
}

func (p *peer) keyID() string { return p.actor + "#main-key" }

func (p *peer) document() []byte {
	pem, _ := signature.PublicKeyPEM(&p.key.PublicKey)
	b, _ := json.Marshal(map[string]any{
		"id": p.actor, "type": p.typ, "inbox": p.actor + "/inbox", "endpoints": map[string]string{"sharedInbox": "https://" + p.host + "/inbox"},
		"publicKey": map[string]string{"id": p.keyID(), "owner": p.actor, "publicKeyPem": pem},
	})
	return b
}

// web serves the peers' documents to the relay's fetcher.
type web struct {
	mu    sync.Mutex
	peers map[string]*peer
}

func (w *web) Fetch(_ context.Context, u string) (outbound.Document, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, p := range w.peers {
		if u == p.actor {
			return outbound.Document{ID: p.actor, Body: p.document()}, nil
		}
	}
	return outbound.Document{}, &outbound.StatusError{Status: http.StatusNotFound}
}

// posted records what the responder sends.
type posted struct {
	mu   sync.Mutex
	sent []map[string]any
}

func (p *posted) Post(_ context.Context, inbox string, body []byte) (*outbound.Response, error) {
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	m["_inbox"] = inbox
	p.mu.Lock()
	p.sent = append(p.sent, m)
	p.mu.Unlock()
	return &outbound.Response{Status: http.StatusAccepted}, nil
}

type fixture struct {
	log    recordlog.Log
	srv    *httptest.Server
	h      *activitypub.Handler
	store  participation.Store
	web    *web
	posted *posted
	resp   *participation.Responder
	rewind func(by time.Duration)
}

func setup(t *testing.T) *fixture {
	t.Helper()
	db := dbtest.SQLite(t)
	if err := db.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	relayKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	keys, _ := signature.NewRelayKeys("https://relay.example/actor", []*rsa.PrivateKey{relayKey})
	w := &web{peers: map[string]*peer{}}
	store := db.Participation()
	n := 0
	svc := &participation.Service{Store: store, Fetch: w, Relay: domain.Relay{Actor: "https://relay.example/actor", NewID: func() string {
		n++
		return fmt.Sprintf("https://relay.example/activities/%d", n)
	}}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	verify := &appsig.Keys{Store: db.Signature(), Fetch: w, Now: time.Now}
	h := &activitypub.Handler{
		Host: "relay.example", Version: "test", Keys: func() signature.RelayKeys { return keys }, Participation: svc,
		Verify: verify, Limits: &limits.Memory{}, Log: log,
	}
	h.Intake = &intake.Service{
		Store: db.Intake(), Log: db.Log(), Logger: log, Blocked: svc.Blocked,
		Authors: func(ctx context.Context, body []byte, host string) kernel.Signatures {
			return verify.VerifyAuthor(ctx, body, h.Permit(host)).Signatures()
		},
	}
	mux := http.NewServeMux()
	h.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	p := &posted{}
	return &fixture{log: db.Log(), srv: srv, h: h, store: store, web: w, posted: p, resp: &participation.Responder{Store: store, Post: p, Now: time.Now, Log: log}, rewind: dbtest.Rewind(t, db)}
}

func (f *fixture) add(p *peer) { f.web.mu.Lock(); f.web.peers[p.actor] = p; f.web.mu.Unlock() }

// send posts an activity signed by the peer.
func (f *fixture) send(t *testing.T, p *peer, activity map[string]any) int {
	t.Helper()
	body, _ := json.Marshal(activity)
	u, _ := url.Parse("https://relay.example/inbox")
	h, err := signature.Sign(signature.Outgoing{Method: http.MethodPost, URL: u, Body: body, Now: time.Now()}, signature.Signer{KeyID: p.keyID(), Key: p.key}, signature.Cavage)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, f.srv.URL+"/inbox", bytes.NewReader(body))
	req.Header = h
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// flush sends every response, past the delay before it.
func (f *fixture) flush(t *testing.T) {
	t.Helper()
	f.rewind(participation.ResponseDelay + time.Minute)
	for {
		sent, err := f.resp.SendOne(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !sent {
			return
		}
	}
}

func get(t *testing.T, f *fixture, path string) (int, http.Header, map[string]any) {
	t.Helper()
	res, err := http.Get(f.srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var m map[string]any
	_ = json.NewDecoder(res.Body).Decode(&m)
	return res.StatusCode, res.Header, m
}

func TestDocuments(t *testing.T) {
	f := setup(t)
	status, h, a := get(t, f, "/actor")
	if status != 200 || h.Get("Content-Type") != "application/activity+json" {
		t.Fatalf("%d %v", status, h)
	}
	ep, _ := a["endpoints"].(map[string]any)
	pk, _ := a["publicKey"].(map[string]any)
	if a["type"] != "Application" || a["preferredUsername"] != "relay" || a["name"] != "relay.example" ||
		a["inbox"] != "https://relay.example/inbox" || ep["sharedInbox"] != a["inbox"] || a["followers"] != "https://relay.example/followers" ||
		pk["owner"] != "https://relay.example/actor" {
		t.Errorf("%v", a)
	}
	if status, _, _ := get(t, f, "/inbox"); status != http.StatusMethodNotAllowed {
		t.Errorf("GET /inbox: %d", status)
	}
	if status, _, wf := get(t, f, "/.well-known/webfinger?resource=acct:relay@relay.example"); status != 200 || wf["subject"] != "acct:relay@relay.example" {
		t.Errorf("webfinger: %d %v", status, wf)
	}
	if status, _, _ := get(t, f, "/.well-known/webfinger?resource=acct:someone@relay.example"); status != 404 {
		t.Errorf("webfinger of another: %d", status)
	}
	status, _, ni := get(t, f, "/nodeinfo/2.1")
	if sw, _ := ni["software"].(map[string]any); status != 200 || sw["name"] != "mycroblog-relay" {
		t.Errorf("nodeinfo: %d %v", status, ni)
	}
	if status, _, c := get(t, f, "/followers"); status != 200 || c["totalItems"] != 0.0 {
		t.Errorf("followers: %d %v", status, c)
	}
}

func follow(p *peer, id, object string) map[string]any {
	return map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": id, "type": "Follow", "actor": p.actor, "object": object}
}

func TestJoinByApproval(t *testing.T) {
	f := setup(t)
	m := newPeer(t, "mastodon.example", "Application")
	f.add(m)
	if s := f.send(t, m, follow(m, "https://mastodon.example/follows/1", domain.Public)); s != http.StatusAccepted {
		t.Fatalf("the Follow: %d", s)
	}
	rec, found, _ := f.store.Participant(t.Context(), "mastodon.example")
	if !found || rec.Approval != domain.Pending {
		t.Fatalf("%+v", rec)
	}
	f.flush(t)
	if len(f.posted.sent) != 0 {
		t.Fatalf("answered before the operator: %v", f.posted.sent)
	}
	// A pending server's other activities are refused.
	if s := f.send(t, m, map[string]any{"id": "https://mastodon.example/c/1", "type": "Create", "actor": m.actor}); s != http.StatusForbidden {
		t.Errorf("a pending server's Create: %d", s)
	}
	if _, err := f.h.Participation.Approve(t.Context(), "mastodon.example"); err != nil {
		t.Fatal(err)
	}
	f.flush(t)
	if len(f.posted.sent) != 1 || f.posted.sent[0]["type"] != "Accept" || f.posted.sent[0]["_inbox"] != "https://mastodon.example/inbox" {
		t.Fatalf("%v", f.posted.sent)
	}
	if obj, _ := f.posted.sent[0]["object"].(map[string]any); obj["id"] != "https://mastodon.example/follows/1" {
		t.Errorf("the Accept does not embed the Follow: %v", f.posted.sent[0])
	}
	rec, _, _ = f.store.Participant(t.Context(), "mastodon.example")
	if rec.Delivery != domain.Delivering {
		t.Fatalf("after the Accept: %+v", rec.Participant)
	}
	// An Undo of another Follow ends nothing; of this one, it ends the participation.
	undo := func(id string) map[string]any {
		return map[string]any{"id": "https://mastodon.example/undo/" + id, "type": "Undo", "actor": m.actor, "object": follow(m, id, domain.Public)}
	}
	if s := f.send(t, m, undo("https://mastodon.example/follows/0")); s != http.StatusAccepted {
		t.Fatal(s)
	}
	if rec, _, _ := f.store.Participant(t.Context(), "mastodon.example"); rec.Approval != domain.Accepted {
		t.Fatalf("an Undo of another Follow: %+v", rec.Participant)
	}
	if s := f.send(t, m, undo("https://mastodon.example/follows/1")); s != http.StatusAccepted {
		t.Fatal(s)
	}
	if rec, _, _ := f.store.Participant(t.Context(), "mastodon.example"); rec.Approval != domain.Left {
		t.Fatalf("after the Undo: %+v", rec.Participant)
	}
}

func TestJoinOpenLitePub(t *testing.T) {
	f := setup(t)
	if err := f.store.PutSettings(t.Context(), participation.Settings{JoinMode: domain.Open}); err != nil {
		t.Fatal(err)
	}
	a := newPeer(t, "akkoma.example", "Application")
	f.add(a)
	if s := f.send(t, a, follow(a, "https://akkoma.example/follows/1", "https://relay.example/actor")); s != http.StatusAccepted {
		t.Fatal(s)
	}
	f.flush(t)
	if len(f.posted.sent) != 2 || f.posted.sent[0]["type"] != "Accept" || f.posted.sent[1]["type"] != "Follow" ||
		f.posted.sent[1]["_inbox"] != "https://akkoma.example/actor/inbox" {
		t.Fatalf("%v", f.posted.sent)
	}
	// The server accepts the follow-back.
	fb := f.posted.sent[1]["id"].(string)
	if s := f.send(t, a, map[string]any{"id": "https://akkoma.example/accept/1", "type": "Accept", "actor": a.actor, "object": fb}); s != http.StatusAccepted {
		t.Fatal(s)
	}
	if rec, _, _ := f.store.Participant(t.Context(), "akkoma.example"); rec.FollowBack == nil || rec.FollowBack.State != "accepted" {
		t.Fatalf("%+v", rec.Participant)
	}
	if status, _, c := get(t, f, "/following"); status != 200 || c["totalItems"] != 1.0 {
		t.Errorf("following: %v", c)
	}
	// The operator blocks the domain: refused, told so, and the follow-back undone.
	if err := f.h.Participation.Block(t.Context(), "akkoma.example", "test"); err != nil {
		t.Fatal(err)
	}
	f.flush(t)
	if len(f.posted.sent) != 4 || f.posted.sent[2]["type"] != "Reject" || f.posted.sent[3]["type"] != "Undo" {
		t.Fatalf("%v", f.posted.sent)
	}
	if s := f.send(t, a, follow(a, "https://akkoma.example/follows/2", "https://relay.example/actor")); s != http.StatusForbidden {
		t.Errorf("a blocked server: %d", s)
	}
}

func TestInboxRefusals(t *testing.T) {
	f := setup(t)
	person := newPeer(t, "person.example", "Person")
	f.add(person)
	if s := f.send(t, person, follow(person, "https://person.example/follows/1", domain.Public)); s != http.StatusUnprocessableEntity {
		t.Errorf("a person's Follow: %d", s)
	}
	stranger := newPeer(t, "stranger.example", "Application")
	f.add(stranger)
	if s := f.send(t, stranger, map[string]any{"id": "https://stranger.example/c/1", "type": "Create", "actor": stranger.actor}); s != http.StatusForbidden {
		t.Errorf("a stranger's Create: %d", s)
	}
	// Signed by another host's key.
	other := newPeer(t, "other.example", "Application")
	f.add(other)
	body := follow(stranger, "https://stranger.example/follows/1", domain.Public)
	if s := f.send(t, &peer{host: other.host, typ: other.typ, key: other.key, actor: other.actor}, body); s != http.StatusUnauthorized {
		t.Errorf("signed by another host: %d", s)
	}
	// Unsigned.
	res, err := http.Post(f.srv.URL+"/inbox", "application/activity+json", bytes.NewReader([]byte(`{"id":"https://stranger.example/f","type":"Follow","actor":"https://stranger.example/actor","object":"https://relay.example/actor"}`)))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("unsigned: %d", res.StatusCode)
	}
	res, _ = http.Post(f.srv.URL+"/inbox", "application/activity+json", bytes.NewReader([]byte(`not json`)))
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("not JSON: %d", res.StatusCode)
	}
}

// join makes the peer a participant that joined freely.
func (f *fixture) join(t *testing.T, p *peer) {
	t.Helper()
	if err := f.store.PutSettings(t.Context(), participation.Settings{JoinMode: domain.Open}); err != nil {
		t.Fatal(err)
	}
	f.add(p)
	if s := f.send(t, p, follow(p, "https://"+p.host+"/follows/1", domain.Public)); s != http.StatusAccepted {
		t.Fatal(s)
	}
}

// records reads the whole log.
func (f *fixture) records(t *testing.T) []kernel.Record {
	t.Helper()
	var out []kernel.Record
	for p := range kernel.Partitions {
		rs, err := f.log.Read(t.Context(), p, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, rs...)
	}
	return out
}

func TestTake(t *testing.T) {
	f := setup(t)
	server := newPeer(t, "m.example", "Application")
	f.join(t, server)
	alice := &peer{host: "m.example", typ: "Person", key: newPeer(t, "m.example", "Person").key, actor: "https://m.example/users/alice"}
	bob := &peer{host: "m.example", typ: "Person", key: newPeer(t, "m.example", "Person").key, actor: "https://m.example/users/bob"}
	f.add(alice)
	f.add(bob)
	create := func(n string) map[string]any {
		return map[string]any{"id": "https://m.example/notes/" + n + "/activity", "type": "Create", "actor": alice.actor, "to": domain.Public,
			"object": map[string]any{"id": "https://m.example/notes/" + n, "type": "Note", "attributedTo": alice.actor}}
	}
	// Signed by the author, then once more: one record.
	if s := f.send(t, alice, create("1")); s != http.StatusAccepted {
		t.Fatal(s)
	}
	if s := f.send(t, alice, create("1")); s != http.StatusAccepted {
		t.Fatal(s)
	}
	// Signed by the server's actor for its user (GoToSocial).
	if s := f.send(t, server, create("2")); s != http.StatusAccepted {
		t.Fatal(s)
	}
	// Signed by another user of the host: refused.
	if s := f.send(t, bob, create("3")); s != http.StatusUnauthorized {
		t.Errorf("signed by another user: %d", s)
	}
	// The server's boost of its own post (Akkoma), and a boost of what is not its own: dropped with a success.
	boost := map[string]any{"id": "https://m.example/activities/9", "type": "Announce", "actor": server.actor, "object": "https://m.example/notes/1"}
	if s := f.send(t, server, boost); s != http.StatusAccepted {
		t.Fatal(s)
	}
	foreign := map[string]any{"id": "https://m.example/activities/10", "type": "Announce", "actor": server.actor, "object": "https://x.example/notes/1"}
	if s := f.send(t, server, foreign); s != http.StatusAccepted {
		t.Fatal(s)
	}
	// Undo of a boost goes to the intake, Undo of the Follow to the participation.
	undo := map[string]any{"id": "https://m.example/undo/1", "type": "Undo", "actor": alice.actor,
		"object": map[string]any{"id": "https://m.example/users/alice/boosts/1", "type": "Announce", "actor": alice.actor}}
	if s := f.send(t, alice, undo); s != http.StatusAccepted {
		t.Fatal(s)
	}
	// Malformed for the intake.
	if s := f.send(t, alice, map[string]any{"id": "https://m.example/x", "type": "Like", "actor": alice.actor}); s != http.StatusBadRequest {
		t.Errorf("a Like of nothing: %d", s)
	}

	recs := f.records(t)
	kinds := map[kernel.Kind]int{}
	for _, r := range recs {
		kinds[r.Kind]++
		if r.Sender != "m.example" || r.ID == "" || r.Position == 0 || r.Signatures.LD != kernel.Absent {
			t.Errorf("%+v", r)
		}
	}
	if len(recs) != 4 || kinds[kernel.Create] != 2 || kinds[kernel.ServerBoost] != 1 || kinds[kernel.Undo] != 1 {
		t.Fatalf("%v", kinds)
	}

	if s := f.send(t, server, map[string]any{"id": "https://m.example/undo/2", "type": "Undo", "actor": server.actor, "object": "https://m.example/follows/1"}); s != http.StatusAccepted {
		t.Fatal(s)
	}
	if rec, _, _ := f.store.Participant(t.Context(), "m.example"); rec.Approval != domain.Left {
		t.Fatalf("%+v", rec.Participant)
	}
	// Left: no more taken.
	if s := f.send(t, alice, create("4")); s != http.StatusForbidden {
		t.Errorf("after leaving: %d", s)
	}
}

func TestTakeUnavailable(t *testing.T) {
	f := setup(t)
	server := newPeer(t, "m.example", "Application")
	f.join(t, server)
	// The author's key is not known, and the limit of fetches is spent: 503 with Retry-After.
	for range 100 {
		_, _ = f.h.Limits.Allow(t.Context(), "key-fetch:m.example", activitypub.KeyFetchesPerHost)
	}
	carol := &peer{host: "m.example", typ: "Person", key: newPeer(t, "m.example", "Person").key, actor: "https://m.example/users/carol"}
	f.add(carol)
	body, _ := json.Marshal(map[string]any{"id": "https://m.example/d/1", "type": "Delete", "actor": carol.actor, "object": carol.actor})
	u, _ := url.Parse("https://relay.example/inbox")
	h, _ := signature.Sign(signature.Outgoing{Method: http.MethodPost, URL: u, Body: body, Now: time.Now()}, signature.Signer{KeyID: carol.keyID(), Key: carol.key}, signature.Cavage)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, f.srv.URL+"/inbox", bytes.NewReader(body))
	req.Header = h
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" {
		t.Fatalf("%d %q", res.StatusCode, res.Header.Get("Retry-After"))
	}
}
