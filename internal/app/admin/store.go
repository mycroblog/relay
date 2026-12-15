// SPDX-License-Identifier: AGPL-3.0-only

// Package admin holds the procedures of the administration module (ADR-0009): the operators and their logins,
// the participants' administrators, the sessions, the API tokens, and the record of the changes.
package admin

import (
	"context"
	"errors"
	"time"

	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Module is the module's name in the record of changes.
const Module = "admin"

// Operator is a person who operates the relay.
type Operator struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Handle is the passkeys' user handle: random, never shown.
	Handle  []byte    `json:"-"`
	Created time.Time `json:"-"`
}

// Passkey is an operator's passkey.
type Passkey struct {
	ID       []byte    `json:"-"` // the credential's ID
	Operator string    `json:"operator"`
	Name     string    `json:"name"`
	Data     []byte    `json:"-"` // the credential as the passkey library keeps it
	Created  time.Time `json:"-"`
	Used     time.Time `json:"-"`
}

// Identity links an operator to an account at the OIDC provider: by issuer and subject, never by e-mail address
// (ADR-0009 §2).
type Identity struct {
	Operator string    `json:"operator"`
	Issuer   string    `json:"issuer"`
	Subject  string    `json:"subject"`
	Created  time.Time `json:"-"`
}

// Invitation lets someone become an operator once.
type Invitation struct {
	Hash    []byte    `json:"-"`
	Kind    string    `json:"kind"` // InviteKind or EnrollKind
	Name    string    `json:"name"` // the name the inviter gave
	By      string    `json:"by"`   // the inviting operator; empty for an enrollment
	Expires time.Time `json:"-"`
}

// The kinds of invitations.
const (
	InviteKind = "invite" // an operator's invitation (ADR-0009 §2)
	EnrollKind = "enroll" // the URL issued at startup
)

// Session is a login.
type Session struct {
	Hash     []byte
	Kind     admin.Kind // Operator or Admin
	Operator string     // of an operator
	Host     string     // of a participant's administrator
	Name     string
	Expires  time.Time
}

// Token is an API token. Only its hash is kept (ADR-0009 §3).
type Token struct {
	ID       string    `json:"id"`
	Hash     []byte    `json:"-"`
	Name     string    `json:"name"`
	Write    bool      `json:"write"`
	Operator string    `json:"operator"` // who issued it: it ends with them
	Expires  time.Time `json:"expires"`
	Created  time.Time `json:"-"`
	Used     time.Time `json:"-"`
}

// Client is the relay's OAuth client at a participant's server.
type Client struct {
	Host, Redirect   string
	ClientID, Secret string // Secret is empty for a public client
	AuthorizeURL     string
	TokenURL         string
	RevokeURL        string
	Scope            string
	PKCE             bool
}

// OperatorState is what a change of an operator records (ADR-0009 §6).
type OperatorState struct {
	Name       string `json:"name"`
	Invitation string `json:"invitation,omitempty"` // the kind of invitation they came with
	InvitedBy  string `json:"invited_by,omitempty"`
}

// LoginState is what a change of an operator's ways to log in records: never a secret.
type LoginState struct {
	Passkey string `json:"passkey,omitempty"` // its name
	Issuer  string `json:"issuer,omitempty"`
	Subject string `json:"subject,omitempty"`
}

// TokenState is what a change of a token records: never the token.
type TokenState struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Write    bool      `json:"write"`
	Operator string    `json:"operator"`
	Expires  time.Time `json:"expires"`
}

// TokenStateOf is the TokenState of a token.
func TokenStateOf(t Token) TokenState {
	return TokenState{ID: t.ID, Name: t.Name, Write: t.Write, Operator: t.Operator, Expires: t.Expires.UTC().Truncate(time.Second)}
}

// The errors of the store.
var (
	// ErrInvitation: the invitation is not known, was used, or expired.
	ErrInvitation = errors.New("the invitation is not valid")
	// ErrLastOperator: the last operator may not leave (ADR-0009 §2).
	ErrLastOperator = errors.New("the last operator may not be removed")
	// ErrLastLogin: an operator may not remove their last way to log in.
	ErrLastLogin = errors.New("the last way to log in may not be removed")
	// ErrNotFound: no such thing.
	ErrNotFound = errors.New("not found")
)

// Store keeps the administration module's state. The times of expiry are by the database's clock. Every method
// that changes the operators, their logins, the invitations or the tokens records the change, in its transaction,
// when someone asked for it under the context (ADR-0009 §6); never a secret.
type Store interface {
	Operators(ctx context.Context) ([]Operator, error)
	Operator(ctx context.Context, id string) (Operator, bool, error)
	OperatorByHandle(ctx context.Context, handle []byte) (Operator, bool, error)
	OperatorByIdentity(ctx context.Context, issuer, subject string) (Operator, bool, error)
	// AddOperator uses the invitation and adds the operator with their first way to log in, a passkey or an
	// identity, in one transaction. ErrInvitation when the invitation cannot be used.
	AddOperator(ctx context.Context, invitation []byte, o Operator, p *Passkey, i *Identity) error
	// RemoveOperator removes the operator with their passkeys, identities, sessions and tokens. ErrLastOperator
	// for the last one, ErrNotFound for none.
	RemoveOperator(ctx context.Context, id string) error

	Passkeys(ctx context.Context, operator string) ([]Passkey, error)
	Passkey(ctx context.Context, id []byte) (Passkey, bool, error)
	AddPasskey(ctx context.Context, p Passkey) error
	// UsePasskey keeps what the passkey library updated of a passkey at a login.
	UsePasskey(ctx context.Context, id, data []byte) error
	// RemovePasskey: ErrLastLogin when it is the operator's last way to log in, ErrNotFound for none.
	RemovePasskey(ctx context.Context, operator string, id []byte) error

	Identities(ctx context.Context, operator string) ([]Identity, error)
	AddIdentity(ctx context.Context, i Identity) error
	// RemoveIdentity: ErrLastLogin when it is the operator's last way to log in, ErrNotFound for none.
	RemoveIdentity(ctx context.Context, operator, issuer, subject string) error

	// AddInvitation keeps an invitation for ttl.
	AddInvitation(ctx context.Context, i Invitation, ttl time.Duration) error
	// Invitation returns an invitation that may be used.
	Invitation(ctx context.Context, hash []byte) (Invitation, bool, error)

	// AddSession keeps a session for life; an operator's ends after idle without a touch.
	AddSession(ctx context.Context, s Session, life, idle time.Duration) error
	// Session returns a session that did not end, and extends an operator's idle time.
	Session(ctx context.Context, hash []byte, idle time.Duration) (Session, bool, error)
	RemoveSession(ctx context.Context, hash []byte) error

	// AddToken keeps a token until its Expires.
	AddToken(ctx context.Context, t Token) error
	Tokens(ctx context.Context) ([]Token, error)
	// TokenByHash returns a token that did not expire, and notes its use.
	TokenByHash(ctx context.Context, hash []byte) (Token, bool, error)
	// RemoveToken: ErrNotFound for none.
	RemoveToken(ctx context.Context, id string) error

	// PutCeremony keeps what a login or registration through the browser needs at its end, for ttl, and
	// TakeCeremony returns it once.
	PutCeremony(ctx context.Context, hash, data []byte, ttl time.Duration) error
	TakeCeremony(ctx context.Context, hash []byte) ([]byte, bool, error)

	// Client returns the relay's OAuth client at a server for the redirect, and PutClient keeps one.
	Client(ctx context.Context, host, redirect string) (Client, bool, error)
	PutClient(ctx context.Context, c Client) error

	// PutProof keeps the value that proves a domain for ttl, and Proof returns it.
	PutProof(ctx context.Context, host, value string, ttl time.Duration) error
	Proof(ctx context.Context, host string) (string, bool, error)

	// Sweep forgets what ended: sessions, ceremonies, proofs, invitations, and tokens.
	Sweep(ctx context.Context) error

	// Changes returns a page of the changes recorded, newest first.
	Changes(ctx context.Context, q kernel.Changes) ([]kernel.Change, error)
}
