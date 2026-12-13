// SPDX-License-Identifier: AGPL-3.0-only

package signature_test

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/domain/signature"
	"github.com/mycroblog/relay/test/interop/probe"
)

var (
	keyOnce sync.Once
	testKey *rsa.PrivateKey
)

func key(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		testKey = k
	})
	return testKey
}

var now = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

// signed returns a request to relay.example signed by the relay's own signer.
func signed(t *testing.T, scheme signature.Scheme, body []byte, at time.Time) signature.Request {
	t.Helper()
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	u, _ := url.Parse("https://relay.example/inbox?x=1")
	h, err := signature.Sign(signature.Outgoing{Method: method, URL: u, Body: body, Now: at},
		signature.Signer{KeyID: "https://peer.example/actor#main-key", Key: key(t)}, scheme)
	if err != nil {
		t.Fatal(err)
	}
	return signature.Request{Method: method, Target: "/inbox?x=1", Host: "relay.example", Header: h, Body: body}
}

func TestRoundTrip(t *testing.T) {
	for _, scheme := range []signature.Scheme{signature.Cavage, signature.RFC9421} {
		for _, body := range [][]byte{nil, []byte(`{"type":"Create"}`)} {
			r := signed(t, scheme, body, now)
			s, err := signature.Parse(r, now, signature.DefaultWindow)
			if err != nil {
				t.Fatalf("%s: %v", scheme, err)
			}
			if s.Scheme != scheme || s.KeyID != "https://peer.example/actor#main-key" {
				t.Errorf("%s: %+v", scheme, s)
			}
			if err := s.Verify(&key(t).PublicKey); err != nil {
				t.Errorf("%s: %v", scheme, err)
			}
			other, _ := rsa.GenerateKey(rand.Reader, 2048)
			if err := s.Verify(&other.PublicKey); !errors.Is(err, signature.ErrMismatch) {
				t.Errorf("%s: another key: %v", scheme, err)
			}
		}
	}
}

func TestRefusals(t *testing.T) {
	body := []byte(`{"type":"Create"}`)
	for _, scheme := range []signature.Scheme{signature.Cavage, signature.RFC9421} {
		cases := map[string]struct {
			r    signature.Request
			want error
		}{}
		r := signed(t, scheme, body, now)
		r.Body = []byte(`{"type":"Delete"}`)
		cases["another body"] = struct {
			r    signature.Request
			want error
		}{r, signature.ErrDigest}
		cases["too old"] = struct {
			r    signature.Request
			want error
		}{signed(t, scheme, body, now.Add(-13*time.Hour)), signature.ErrTime}
		cases["from the future"] = struct {
			r    signature.Request
			want error
		}{signed(t, scheme, body, now.Add(2*time.Hour)), signature.ErrTime}
		r = signed(t, scheme, nil, now)
		r.Header = http.Header{}
		cases["unsigned"] = struct {
			r    signature.Request
			want error
		}{r, signature.ErrUnsigned}
		for name, c := range cases {
			if _, err := signature.Parse(c.r, now, signature.DefaultWindow); !errors.Is(err, c.want) {
				t.Errorf("%s: %s: %v, want %v", scheme, name, err, c.want)
			}
		}
		// Another host or target parses, and does not verify.
		for _, change := range []func(*signature.Request){
			func(r *signature.Request) { r.Host = "other.example" },
			func(r *signature.Request) { r.Target = "/inbox?x=2" },
			func(r *signature.Request) { r.Method = http.MethodPut },
		} {
			r := signed(t, scheme, body, now)
			change(&r)
			s, err := signature.Parse(r, now, signature.DefaultWindow)
			if err == nil {
				err = s.Verify(&key(t).PublicKey)
			}
			if err == nil {
				t.Errorf("%s: a changed request verifies", scheme)
			}
		}
	}
}

func TestCoverageRequired(t *testing.T) {
	body := []byte("{}")
	// Coverage is checked before the key is known, so the signature itself does not matter here.
	for headers, want := range map[string]error{
		"date digest":                       signature.ErrCoverage, // no target, no host
		"(request-target) host date":        signature.ErrCoverage, // a body without its digest
		"(request-target) host digest":      signature.ErrCoverage, // no time
		"(request-target) host date digest": nil,
	} {
		h := http.Header{}
		h.Set("Date", now.Format(http.TimeFormat))
		h.Set("Digest", "SHA-256=RBNvo1WzZ4oRRq0W9+hknpT7T8If536DEMBg9hyq/4o=")
		h.Set("Signature", `keyId="k",algorithm="rsa-sha256",headers="`+headers+`",signature="AAAA"`)
		_, err := signature.Parse(signature.Request{Method: "POST", Target: "/", Host: "x", Header: h, Body: body}, now, signature.DefaultWindow)
		if !errors.Is(err, want) && (want != nil || err != nil) {
			t.Errorf("headers=%q: %v, want %v", headers, err, want)
		}
	}
}

// TestAgainstProbe checks the signatures against the probe relay of the interoperability tests, an independent
// implementation that real Mastodon, Misskey, GoToSocial, Akkoma and my accepted and were accepted by.
func TestAgainstProbe(t *testing.T) {
	pk := probe.Key{ID: "https://peer.example/actor#main-key", Private: key(t)}
	pem := pk.PublicPEM()
	pub, err := signature.ParsePublicKeyPEM(pem)
	if err != nil {
		t.Fatal(err)
	}
	for _, scheme := range []probe.Scheme{probe.Cavage, probe.RFC9421} {
		for _, body := range [][]byte{nil, []byte(`{"type":"Announce"}`)} {
			method := http.MethodGet
			if body != nil {
				method = http.MethodPost
			}
			// probe signs, the domain verifies.
			out, _ := http.NewRequest(method, "https://relay.example/inbox", nil)
			if err := probe.Sign(out, body, pk, scheme); err != nil {
				t.Fatal(err)
			}
			s, err := signature.Parse(signature.Request{Method: method, Target: "/inbox", Host: "relay.example", Header: out.Header, Body: body},
				time.Now(), signature.DefaultWindow)
			if err != nil {
				t.Fatalf("%s %s: %v", scheme, method, err)
			}
			if err := s.Verify(pub); err != nil {
				t.Errorf("%s %s: %v", scheme, method, err)
			}
			// The domain signs, probe verifies.
			u, _ := url.Parse("https://relay.example/inbox")
			h, err := signature.Sign(signature.Outgoing{Method: method, URL: u, Body: body, Now: time.Now()},
				signature.Signer{KeyID: pk.ID, Key: key(t)}, signature.Scheme(scheme))
			if err != nil {
				t.Fatal(err)
			}
			in := httptest.NewRequest(method, "/inbox", nil)
			in.Header = h
			ps, err := probe.ParseSignature(in, "relay.example", body)
			if err != nil {
				t.Fatalf("%s %s: probe: %v", scheme, method, err)
			}
			if err := ps.Verify(pem); err != nil {
				t.Errorf("%s %s: probe: %v", scheme, method, err)
			}
		}
	}
}
