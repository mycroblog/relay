// SPDX-License-Identifier: AGPL-3.0-only

// Package googletoken checks the tokens by which Pub/Sub and Cloud Scheduler tell who calls (ADR-0013 §1).
package googletoken

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/api/idtoken"
)

// ErrCaller means that the token is not of the service account, or not for the relay.
var ErrCaller = errors.New("googletoken: not a caller that is allowed")

// Verifier checks tokens that Google signed.
type Verifier struct {
	Audience       string
	ServiceAccount string

	v *idtoken.Validator
}

// New returns a verifier for the calls of the service account with tokens for the audience. Both are needed.
func New(ctx context.Context, audience, serviceAccount string, opts ...idtoken.ClientOption) (*Verifier, error) {
	if audience == "" || serviceAccount == "" {
		return nil, errors.New("googletoken: an audience and a service account are needed")
	}
	v, err := idtoken.NewValidator(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("googletoken: %w", err)
	}
	return &Verifier{Audience: audience, ServiceAccount: serviceAccount, v: v}, nil
}

// Verify checks a token: its signature, its time, its issuer, its audience and whose it is.
func (v *Verifier) Verify(ctx context.Context, token string) error {
	p, err := v.v.Validate(ctx, token, v.Audience)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCaller, err)
	}
	email, _ := p.Claims["email"].(string)
	verified, _ := p.Claims["email_verified"].(bool)
	switch {
	case p.Issuer != "https://accounts.google.com" && p.Issuer != "accounts.google.com":
		return fmt.Errorf("%w: issued by %q", ErrCaller, p.Issuer)
	case !verified || email != v.ServiceAccount:
		return fmt.Errorf("%w: of %q", ErrCaller, email)
	}
	return nil
}
