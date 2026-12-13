// SPDX-License-Identifier: AGPL-3.0-only

package outbound_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// server answers like a remote server: it takes one form of signature, and serves a document.
type server struct {
	takes    signature.Scheme
	status   int
	ctype    string
	body     string
	finalURL string
	seen     []signature.Scheme
}

func (s *server) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	scheme := signature.Cavage
	if r.Header.Get("Signature-Input") != "" {
		scheme = signature.RFC9421
	}
	s.seen = append(s.seen, scheme)
	if r.Purpose != outbound.Fetch || r.Method != http.MethodGet || r.Header.Get("Accept") != outbound.Accept {
		return &outbound.Response{Status: http.StatusBadRequest, URL: r.URL}, nil
	}
	if scheme != s.takes {
		return &outbound.Response{Status: http.StatusUnauthorized, URL: r.URL}, nil
	}
	u := r.URL
	if s.finalURL != "" {
		u, _ = url.Parse(s.finalURL)
	}
	h := http.Header{}
	h.Set("Content-Type", s.ctype)
	return &outbound.Response{Status: s.status, Header: h, Body: []byte(s.body), URL: u}, nil
}

func fetcher(t *testing.T, s *server) *outbound.Fetcher {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &outbound.Fetcher{
		Client:  s,
		Key:     func() signature.Signer { return signature.Signer{KeyID: "https://relay.example/actor#key-1", Key: k} },
		Schemes: &outbound.MemorySchemes{},
		Now:     time.Now,
	}
}

const doc = `{"id":"https://peer.example/users/alice","type":"Person"}`

func TestFetch(t *testing.T) {
	s := &server{takes: signature.Cavage, status: 200, ctype: "application/activity+json; charset=utf-8", body: doc}
	f := fetcher(t, s)
	d, err := f.Fetch(t.Context(), "https://peer.example/users/alice#main-key")
	if err != nil || d.ID != "https://peer.example/users/alice" {
		t.Fatalf("%+v %v", d, err)
	}
	if len(s.seen) != 1 {
		t.Errorf("%d requests", len(s.seen))
	}
}

// A host that refuses draft-cavage gets RFC 9421, and is remembered (ADR-0005 §3).
func TestFetchOtherScheme(t *testing.T) {
	s := &server{takes: signature.RFC9421, status: 200, ctype: "application/ld+json; profile=\"https://www.w3.org/ns/activitystreams\"", body: doc}
	f := fetcher(t, s)
	for range 2 {
		if _, err := f.Fetch(t.Context(), "https://peer.example/users/alice"); err != nil {
			t.Fatal(err)
		}
	}
	want := []signature.Scheme{signature.Cavage, signature.RFC9421, signature.RFC9421}
	if len(s.seen) != len(want) {
		t.Fatalf("%v", s.seen)
	}
	for i := range want {
		if s.seen[i] != want[i] {
			t.Fatalf("%v, want %v", s.seen, want)
		}
	}
}

func TestFetchRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		s    server
		want error
	}{
		"gone":            {server{takes: signature.Cavage, status: 410, ctype: "application/activity+json", body: doc}, outbound.ErrStatus},
		"both refused":    {server{takes: "none", status: 200, ctype: "application/activity+json", body: doc}, outbound.ErrStatus},
		"html":            {server{takes: signature.Cavage, status: 200, ctype: "text/html", body: doc}, outbound.ErrDocument},
		"not json":        {server{takes: signature.Cavage, status: 200, ctype: "application/activity+json", body: "<html>"}, outbound.ErrDocument},
		"another host":    {server{takes: signature.Cavage, status: 200, ctype: "application/activity+json", body: `{"id":"https://evil.example/users/alice"}`}, outbound.ErrDocument},
		"redirected away": {server{takes: signature.Cavage, status: 200, ctype: "application/activity+json", body: doc, finalURL: "https://evil.example/x"}, outbound.ErrDocument},
		"no id":           {server{takes: signature.Cavage, status: 200, ctype: "application/activity+json", body: `{"type":"Person"}`}, outbound.ErrDocument},
	} {
		s := c.s
		_, err := fetcher(t, &s).Fetch(t.Context(), "https://peer.example/users/alice")
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	var se *outbound.StatusError
	s := server{takes: signature.Cavage, status: 404}
	if _, err := fetcher(t, &s).Fetch(t.Context(), "https://peer.example/x"); !errors.As(err, &se) || se.Status != 404 {
		t.Errorf("the status: %v", err)
	}
}
