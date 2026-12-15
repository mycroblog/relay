// SPDX-License-Identifier: AGPL-3.0-only

package admin

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/mycroblog/relay/internal/domain/admin"
)

// OIDC is the operators' OIDC provider, set at startup (ADR-0009 §2). The relay reaches it with its own client:
// the operator chose it, and it may be inside their network (ADR-0012 §9).
type OIDC struct {
	Issuer, ClientID, ClientSecret string
	HTTP                           *http.Client

	mu       sync.Mutex
	provider *oidc.Provider
}

func (o *OIDC) context(ctx context.Context) context.Context {
	if o.HTTP == nil {
		return ctx
	}
	return oidc.ClientContext(ctx, o.HTTP)
}

// discover reads the provider's metadata once it answers.
func (o *OIDC) discover(ctx context.Context) (*oidc.Provider, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider != nil {
		return o.provider, nil
	}
	p, err := oidc.NewProvider(o.context(ctx), o.Issuer)
	if err != nil {
		return nil, fmt.Errorf("the OIDC provider %s: %w", o.Issuer, err)
	}
	o.provider = p
	return p, nil
}

func (s *Service) oauth(p *oidc.Provider) *oauth2.Config {
	return &oauth2.Config{ClientID: s.OIDC.ClientID, ClientSecret: s.OIDC.ClientSecret, Endpoint: p.Endpoint(),
		RedirectURL: s.Origin + OIDCCallbackPath, Scopes: []string{oidc.ScopeOpenID}}
}

// What a login with the OIDC provider is for.
const (
	OIDCLogin  = "login"  // an operator logs in
	OIDCEnroll = "enroll" // with an invitation, someone becomes an operator
	OIDCLink   = "link"   // the operator in the session adds the account as a way to log in
)

// BeginOIDC starts a login with the OIDC provider, for purpose. An enrollment takes the invitation's secret, and
// a link the operator in the session. It returns where to send the browser.
func (s *Service) BeginOIDC(ctx context.Context, purpose, invitation string, p admin.Principal) (redirect, secret string, err error) {
	if s.OIDC == nil {
		return "", "", ErrNoOIDC
	}
	c := ceremony{Kind: ceremonyOIDC, Return: purpose, State: strings.ToLower(rand.Text()), Nonce: strings.ToLower(rand.Text()),
		Verifier: oauth2.GenerateVerifier()}
	switch purpose {
	case OIDCLogin:
	case OIDCEnroll:
		inv, err := s.Invitation(ctx, invitation)
		if err != nil {
			return "", "", err
		}
		c.Invitation = admin.Hash(invitation)
		c.Operator = Operator{ID: newID(), Name: inv.Name, Handle: make([]byte, 64)}
		_, _ = rand.Read(c.Operator.Handle)
		c.Handle = c.Operator.Handle
	case OIDCLink:
		if err := inSession(p); err != nil {
			return "", "", err
		}
		c.Operator = Operator{ID: p.ID, Name: p.Name}
	default:
		return "", "", ErrInput
	}
	provider, err := s.OIDC.discover(ctx)
	if err != nil {
		return "", "", err
	}
	if secret, err = s.putCeremony(ctx, c); err != nil {
		return "", "", err
	}
	return s.oauth(provider).AuthCodeURL(c.State, oidc.Nonce(c.Nonce), oauth2.S256ChallengeOption(c.Verifier)), secret, nil
}

// OIDCResult is how a login with the OIDC provider ended: a session for a login and an enrollment; none for a
// link.
type OIDCResult struct {
	Purpose string
	Login   *Login
}

// FinishOIDC ends a login with the OIDC provider with what it sent back. The operator is told apart by the
// issuer and the subject of the ID token, never by an e-mail address (ADR-0009 §2).
func (s *Service) FinishOIDC(ctx context.Context, secret, state, code string) (OIDCResult, error) {
	if s.OIDC == nil {
		return OIDCResult{}, ErrNoOIDC
	}
	c, err := s.takeCeremony(ctx, secret, ceremonyOIDC)
	if err != nil {
		return OIDCResult{}, err
	}
	if state == "" || state != c.State || code == "" {
		return OIDCResult{}, ErrCeremony
	}
	provider, err := s.OIDC.discover(ctx)
	if err != nil {
		return OIDCResult{}, err
	}
	octx := s.OIDC.context(ctx)
	tok, err := s.oauth(provider).Exchange(octx, code, oauth2.VerifierOption(c.Verifier))
	if err != nil {
		return OIDCResult{}, fmt.Errorf("%w: the exchange: %w", ErrUnauthenticated, err)
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		return OIDCResult{}, fmt.Errorf("%w: no ID token", ErrUnauthenticated)
	}
	id, err := provider.VerifierContext(octx, &oidc.Config{ClientID: s.OIDC.ClientID}).Verify(octx, raw)
	if err != nil {
		return OIDCResult{}, fmt.Errorf("%w: the ID token: %w", ErrUnauthenticated, err)
	}
	if id.Nonce != c.Nonce {
		return OIDCResult{}, fmt.Errorf("%w: the nonce", ErrUnauthenticated)
	}
	identity := Identity{Issuer: id.Issuer, Subject: id.Subject}
	switch c.Return {
	case OIDCLogin:
		o, ok, err := s.Store.OperatorByIdentity(ctx, identity.Issuer, identity.Subject)
		if err != nil {
			return OIDCResult{}, err
		}
		if !ok {
			// Only registered operators come in (ADR-0009 §2).
			return OIDCResult{}, ErrUnauthenticated
		}
		l, err := s.operatorSession(ctx, o)
		return OIDCResult{Purpose: c.Return, Login: &l}, err
	case OIDCEnroll:
		o := c.Operator
		o.Handle = c.Handle
		identity.Operator = o.ID
		who := admin.Principal{Kind: admin.Operator, ID: o.ID, Name: o.Name}
		if err := s.Store.AddOperator(asked(ctx, who, "operator.add"), c.Invitation, o, nil, &identity); err != nil {
			return OIDCResult{}, err
		}
		s.log().InfoContext(ctx, "an operator joined", "operator", o.ID)
		l, err := s.operatorSession(ctx, o)
		return OIDCResult{Purpose: c.Return, Login: &l}, err
	case OIDCLink:
		identity.Operator = c.Operator.ID
		who := admin.Principal{Kind: admin.Operator, ID: c.Operator.ID, Name: c.Operator.Name}
		return OIDCResult{Purpose: c.Return}, s.Store.AddIdentity(asked(ctx, who, "identity.add"), identity)
	}
	return OIDCResult{}, ErrCeremony
}

// Identities lists the accounts at the OIDC provider of the operator in the session.
func (s *Service) Identities(ctx context.Context, p admin.Principal) ([]Identity, error) {
	if err := inSession(p); err != nil {
		return nil, err
	}
	return s.Store.Identities(ctx, p.ID)
}

// RemoveIdentity removes an account at the OIDC provider from the operator in the session; their last way to
// log in stays.
func (s *Service) RemoveIdentity(ctx context.Context, p admin.Principal, issuer, subject string) error {
	if err := inSession(p); err != nil {
		return err
	}
	return s.Store.RemoveIdentity(asked(ctx, p, "identity.remove"), p.ID, issuer, subject)
}
