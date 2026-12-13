// SPDX-License-Identifier: AGPL-3.0-only

package outbound

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// ContentType is the type of the activities that the relay sends.
const ContentType = "application/activity+json"

// Sender posts activities with a signature, in the form that each host takes (ADR-0005 §3).
type Sender struct {
	Client Client
	// Key is the relay's key to sign with for the host: during a change of keys, it differs per host (ADR-0005 §5).
	Key func(host string) signature.Signer
	// Other is the relay's other key for the host while it changes keys: a host that answers 401 is tried with it
	// (ADR-0005 §5). Nil, or false, when there is none.
	Other   func(host string) (signature.Signer, bool)
	Schemes Schemes
	Now     func() time.Time
}

// Post sends the activity to the inbox. The response's status is the answer; the caller decides what it means.
func (s *Sender) Post(ctx context.Context, inbox string, body []byte) (*Response, error) {
	u, err := url.Parse(inbox)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrForbidden, err)
	}
	host := u.Hostname()
	post := func(key signature.Signer, scheme signature.Scheme) (*Response, error) {
		h, err := signature.Sign(signature.Outgoing{Method: http.MethodPost, URL: u, Body: body, Now: s.Now()}, key, scheme)
		if err != nil {
			return nil, err
		}
		h.Set("Content-Type", ContentType)
		return s.Client.Do(ctx, Request{Purpose: Deliver, Method: http.MethodPost, URL: u, Header: h, Body: body})
	}
	res, err := signedWithFallback(ctx, s.Schemes, host, func(scheme signature.Scheme) (*Response, error) {
		return post(s.Key(host), scheme)
	})
	if err != nil || res.Status != http.StatusUnauthorized || s.Other == nil {
		return res, err
	}
	other, ok := s.Other(host)
	if !ok {
		return res, nil
	}
	scheme, err := s.Schemes.Scheme(ctx, host)
	if err != nil {
		return nil, err
	}
	return post(other, scheme)
}
