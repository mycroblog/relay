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
	Key     func(host string) signature.Signer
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
	return signedWithFallback(ctx, s.Schemes, host, func(scheme signature.Scheme) (*Response, error) {
		h, err := signature.Sign(signature.Outgoing{Method: http.MethodPost, URL: u, Body: body, Now: s.Now()}, s.Key(host), scheme)
		if err != nil {
			return nil, err
		}
		h.Set("Content-Type", ContentType)
		return s.Client.Do(ctx, Request{Purpose: Deliver, Method: http.MethodPost, URL: u, Header: h, Body: body})
	})
}
