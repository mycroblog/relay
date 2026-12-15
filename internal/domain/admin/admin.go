// SPDX-License-Identifier: AGPL-3.0-only

// Package admin holds the decisions of the administration module (ADR-0009): who may do what, how long the
// sessions, invitations and tokens last, and how a participant's administrator is told apart.
package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"strings"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// How long things last (ADR-0009 §2 to §4).
const (
	OperatorSession = 12 * time.Hour      // from the login
	OperatorIdle    = 2 * time.Hour       // without a request
	AdminSession    = time.Hour           // a participant's administrator: never extended
	Invitation      = 7 * 24 * time.Hour  // an operator's invitation of another
	Enrollment      = time.Hour           // the URL issued at startup
	DomainProof     = 24 * time.Hour      // the value to publish to prove a domain
	TokenDefault    = 90 * 24 * time.Hour // an API token when none is chosen
	TokenMax        = 365 * 24 * time.Hour
	Ceremony        = 10 * time.Minute // a login or registration that goes through the browser
)

// Kind is a kind of user. An operator and a participant's administrator are kept apart: no session is both
// (ADR-0009 §1).
type Kind string

// The kinds of users.
const (
	Operator Kind = "operator"
	Admin    Kind = "admin" // a participant's administrator
	Token    Kind = "token" // an API token, which acts as an operator
)

// Principal is who makes a request.
type Principal struct {
	Kind Kind
	ID   string // the operator's, or the token's
	Name string
	Host string // a participant's administrator: the server, from the session (ADR-0009 §1)
	// Write is false for an API token that only reads.
	Write bool
}

// Who is the principal as the record of changes names it.
func (p Principal) Who() kernel.Who {
	switch p.Kind {
	case Admin:
		return kernel.Who{Kind: kernel.WhoAdmin, ID: p.Host, Name: p.Name}
	case Token:
		return kernel.Who{Kind: kernel.WhoToken, ID: p.ID, Name: p.Name}
	default:
		return kernel.Who{Kind: kernel.WhoOperator, ID: p.ID, Name: p.Name}
	}
}

// ErrForbidden means that the principal may not do what it asked.
var ErrForbidden = errors.New("forbidden")

// Operates reports whether the principal acts on the whole relay, and may change it when write.
func (p Principal) Operates(write bool) error {
	switch {
	case p.Kind == Operator:
		return nil
	case p.Kind == Token && (p.Write || !write):
		return nil
	}
	return ErrForbidden
}

// Administers reports whether the principal may see and change the participant at host: an operator, or that
// participant's administrator. A token that only reads may only see.
func (p Principal) Administers(host string, write bool) error {
	if p.Kind == Admin {
		if p.Host != "" && p.Host == host {
			return nil
		}
		return ErrForbidden
	}
	return p.Operates(write)
}

// The prefixes of the secrets, so that a leaked one is recognized.
const (
	TokenPrefix      = "relay_tok_"
	SessionPrefix    = "relay_ses_"
	InvitationPrefix = "relay_inv_"
	CeremonyPrefix   = "relay_cer_"
)

// NewSecret makes a secret with the prefix and returns it with the hash that is kept of it: only the hash is
// stored, so that the secret cannot be read back (ADR-0009 §3).
func NewSecret(prefix string) (secret string, hash []byte) {
	secret = prefix + strings.ToLower(rand.Text()) + strings.ToLower(rand.Text())
	return secret, Hash(secret)
}

// Hash is what is kept of a secret.
func Hash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// ErrExpiry means that the expiry of a token is out of range.
var ErrExpiry = errors.New("a token lasts from a minute to a year")

// TokenExpiry returns when a token issued at now for ttl expires: every token has one, of at most TokenMax
// (ADR-0009 §3). A ttl of 0 is TokenDefault.
func TokenExpiry(now time.Time, ttl time.Duration) (time.Time, error) {
	if ttl == 0 {
		ttl = TokenDefault
	}
	if ttl < time.Minute || ttl > TokenMax {
		return time.Time{}, ErrExpiry
	}
	return now.Add(ttl), nil
}
