// SPDX-License-Identifier: AGPL-3.0-only

package admintest

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
)

// Provider is an OIDC provider that logs in whoever it is told to.
type Provider struct {
	*httptest.Server
	key *rsa.PrivateKey

	mu    sync.Mutex
	codes map[string]codeRequest // by code
}

type codeRequest struct {
	subject, nonce, challenge string
}

// NewProvider starts a provider for the client "relay".
func NewProvider(t *testing.T) *Provider {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{key: key, codes: map[string]codeRequest{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/jwks", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "k", "alg": "RS256", "use": "sig",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id, secret, _ := r.BasicAuth()
		if id == "" {
			id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		}
		p.mu.Lock()
		c, ok := p.codes[r.PostForm.Get("code")]
		delete(p.codes, r.PostForm.Get("code"))
		p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || id != "relay" || secret != "secret" || base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 60, "id_token": p.sign(c.subject, c.nonce)})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Provider) sign(subject, nonce string) string {
	head, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "k", "typ": "JWT"})
	now := time.Now()
	body, _ := json.Marshal(map[string]any{"iss": p.URL, "sub": subject, "aud": "relay", "exp": now.Add(time.Minute).Unix(),
		"iat": now.Unix(), "nonce": nonce, "email": subject + "@idp.example"})
	in := b64(head) + "." + b64(body)
	sum := sha256.Sum256([]byte(in))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	return in + "." + b64(sig)
}

// Authorize is the provider's screen: it logs subject in for the request at the URL, and returns the URL
// that it sends the browser back to.
func (p *Provider) Authorize(t *testing.T, raw, subject string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != "relay" || q.Get("code_challenge_method") != "S256" || !strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("an authorization request: %s", raw)
	}
	code := strings.ToLower(rand.Text())
	p.mu.Lock()
	p.codes[code] = codeRequest{subject: subject, nonce: q.Get("nonce"), challenge: q.Get("code_challenge")}
	p.mu.Unlock()
	return url.Values{"code": {code}, "state": {q.Get("state")}}
}

// Servers are participants' servers as the relay reaches them through the outbound client.
type Servers struct {
	mu     sync.Mutex
	routes map[string]func(r outbound.Request) (int, string) // by method and URL without the query
	Calls  []string
}

// Handle answers a request of the method to the URL.
func (s *Servers) Handle(method, raw string, f func(r outbound.Request) (int, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.routes == nil {
		s.routes = map[string]func(outbound.Request) (int, string){}
	}
	s.routes[method+" "+raw] = f
}

// Do implements outbound.Client.
func (s *Servers) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	u := *r.URL
	u.RawQuery = ""
	key := r.Method + " " + u.String()
	s.mu.Lock()
	s.Calls = append(s.Calls, key)
	f, ok := s.routes[key]
	s.mu.Unlock()
	if !ok {
		return &outbound.Response{Status: http.StatusNotFound, Header: http.Header{}, Body: []byte("not found"), URL: r.URL}, nil
	}
	status, body := f(r)
	return &outbound.Response{Status: status, Header: http.Header{}, Body: []byte(body), URL: r.URL}, nil
}

// form reads a request's form.
func form(r outbound.Request) url.Values {
	v, _ := url.ParseQuery(string(r.Body))
	return v
}
