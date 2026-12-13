package probe

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSignatureRoundTrip(t *testing.T) {
	k, err := NewKey("https://relay.test/actor#main-key")
	if err != nil {
		t.Fatal(err)
	}
	for _, scheme := range []Scheme{Cavage, RFC9421} {
		for _, body := range [][]byte{nil, []byte(`{"type":"Create"}`)} {
			method := http.MethodGet
			if body != nil {
				method = http.MethodPost
			}
			out, err := http.NewRequest(method, "https://peer.test/inbox?a=b", nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := Sign(out, body, k, scheme); err != nil {
				t.Fatal(err)
			}
			in := httptest.NewRequest(method, "/inbox?a=b", nil)
			in.Header = out.Header
			s, err := ParseSignature(in, "peer.test", body)
			if err != nil {
				t.Fatalf("%s %s: %v", scheme, method, err)
			}
			if s.Scheme != scheme || s.KeyID != k.ID {
				t.Errorf("%s %s: parsed as %s of %s", scheme, method, s.Scheme, s.KeyID)
			}
			if err := s.Verify(k.PublicPEM()); err != nil {
				t.Errorf("%s %s: %v", scheme, method, err)
			}
			if other, err := ParseSignature(in, "other.test", body); err == nil && other.Verify(k.PublicPEM()) == nil {
				t.Errorf("%s %s: verifies for another host", scheme, method)
			}
			if body != nil {
				if _, err := ParseSignature(in, "peer.test", []byte("{}")); err == nil || !strings.Contains(err.Error(), "match the body") {
					t.Errorf("%s: another body: %v", scheme, err)
				}
			}
		}
	}
}
