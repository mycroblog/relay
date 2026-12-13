// SPDX-License-Identifier: AGPL-3.0-only

package outbound_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/signature"
)

type inbox struct {
	takes signature.Scheme
	seen  []signature.Scheme
}

func (s *inbox) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	scheme := signature.Cavage
	if r.Header.Get("Signature-Input") != "" {
		scheme = signature.RFC9421
	}
	s.seen = append(s.seen, scheme)
	if r.Purpose != outbound.Deliver || r.Method != http.MethodPost || r.Header.Get("Content-Type") != outbound.ContentType {
		return &outbound.Response{Status: http.StatusBadRequest}, nil
	}
	if scheme != s.takes {
		return &outbound.Response{Status: http.StatusUnauthorized}, nil
	}
	return &outbound.Response{Status: http.StatusAccepted}, nil
}

func TestPostFallsBackAndRemembers(t *testing.T) {
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	in := &inbox{takes: signature.RFC9421}
	schemes := &outbound.MemorySchemes{}
	s := &outbound.Sender{Client: in, Schemes: schemes, Now: time.Now,
		Key: func(string) signature.Signer {
			return signature.Signer{KeyID: "https://relay.example/actor#key-1", Key: k}
		}}
	for range 2 {
		res, err := s.Post(t.Context(), "https://peer.example/inbox", []byte(`{}`))
		if err != nil || res.Status != http.StatusAccepted {
			t.Fatalf("%v %+v", err, res)
		}
	}
	if got := fmt.Sprint(in.seen); got != "[draft-cavage rfc9421 rfc9421]" {
		t.Errorf("%s", got)
	}
	// A host that later refuses the remembered form gets the other once, and it is remembered again.
	in.takes = signature.Cavage
	if res, _ := s.Post(t.Context(), "https://peer.example/inbox", []byte(`{}`)); res.Status != http.StatusAccepted {
		t.Fatal(res.Status)
	}
	if v, _ := schemes.Scheme(t.Context(), "peer.example"); v != signature.Cavage {
		t.Errorf("%v", v)
	}
}
