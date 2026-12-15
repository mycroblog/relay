// SPDX-License-Identifier: AGPL-3.0-only

package googletoken_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"math/big"
	"net/http"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/mycroblog/relay/internal/adapter/googletoken"
)

// certs answers with the keys of Google.
type certs struct{ key *rsa.PublicKey }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (c certs) RoundTrip(*http.Request) (*http.Response, error) {
	b, err := json.Marshal(map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k",
		"n": b64(c.key.N.Bytes()), "e": b64(big.NewInt(int64(c.key.E)).Bytes())}}})
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(b))}, err
}

func token(t *testing.T, k *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "k"})
	p, _ := json.Marshal(claims)
	s := b64(h) + "." + b64(p)
	sum := sha256.Sum256([]byte(s))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return s + "." + b64(sig)
}

func TestVerify(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	v, err := googletoken.New(ctx, "https://relay.example", "push@p.iam.gserviceaccount.com",
		option.WithHTTPClient(&http.Client{Transport: certs{&k.PublicKey}}))
	if err != nil {
		t.Fatal(err)
	}
	good := map[string]any{"iss": "https://accounts.google.com", "aud": "https://relay.example", "sub": "1", "email": "push@p.iam.gserviceaccount.com",
		"email_verified": true, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
	if err := v.Verify(ctx, token(t, k, good)); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]map[string]any{
		"another account":    {"email": "other@p.iam.gserviceaccount.com"},
		"not verified":       {"email_verified": false},
		"another audience":   {"aud": "https://other.example"},
		"another issuer":     {"iss": "https://issuer.example"},
		"over":               {"exp": time.Now().Add(-time.Hour).Unix()},
		"without an account": {"email": nil},
	} {
		c := maps.Clone(good)
		maps.Copy(c, change)
		if err := v.Verify(ctx, token(t, k, c)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if err := v.Verify(ctx, token(t, other, good)); err == nil {
		t.Error("another key: taken")
	}
	if err := v.Verify(ctx, ""); err == nil {
		t.Error("no token: taken")
	}
	if _, err := googletoken.New(ctx, "", "x"); err == nil {
		t.Error("without an audience any token would do")
	}
}
