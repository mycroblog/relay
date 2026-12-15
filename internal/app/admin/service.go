// SPDX-License-Identifier: AGPL-3.0-only

package admin

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/participation"
)

// Service authenticates the users of the admin API and keeps the operators, their logins and the tokens
// (ADR-0009).
type Service struct {
	Store Store
	// Host is the relay's host, and Origin the origin of the admin screen and API: https://<host>.
	Host, Origin string
	// Name is how the relay presents itself to the passkeys and the participants' servers.
	Name string
	// OIDC is the operator's OIDC provider; nil when none is set (ADR-0009 §2).
	OIDC *OIDC
	// Client reaches the participants' servers (ADR-0012).
	Client outbound.Client
	// LookupTXT reads the TXT records of a name.
	LookupTXT func(ctx context.Context, name string) ([]string, error)
	// Participant tells the state of a server's participation; found is false for none.
	Participant func(ctx context.Context, host string) (a participation.Approval, found bool, err error)
	Logger      *slog.Logger

	webauthn *webauthn.WebAuthn
}

// The paths of the admin screen and API that the service names in what it returns.
const (
	EnrollPath         = "/admin/enroll"
	OIDCCallbackPath   = "/admin/api/login/oidc/callback"
	ServerCallbackPath = "/admin/api/server/login/callback"
)

// The errors of the service. The store's ErrInvitation, ErrLastOperator, ErrLastLogin and ErrNotFound pass
// through, and admin.ErrForbidden.
var (
	// ErrUnauthenticated: no valid session or token.
	ErrUnauthenticated = errors.New("not logged in")
	// ErrCeremony: the login or registration is not known, ended, or does not match.
	ErrCeremony = errors.New("the login is not valid")
	// ErrNotAdministrator: the account is not its server's administrator (ADR-0009 §4).
	ErrNotAdministrator = errors.New("the account is not the server's administrator")
	// ErrNotParticipant: the server neither participates nor asked to (ADR-0009 §4).
	ErrNotParticipant = errors.New("the server does not participate")
	// ErrProof: the value that proves the domain was not found where it should be published.
	ErrProof = errors.New("the domain is not proved")
	// ErrNoOIDC: no OIDC provider is set.
	ErrNoOIDC = errors.New("no OIDC provider is set")
	// ErrInput: what was asked is malformed.
	ErrInput = errors.New("the request is malformed")
)

// Init prepares the service: the relying party of the passkeys is the relay's host.
func (s *Service) Init() error {
	name := s.Name
	if name == "" {
		name = s.Host
	}
	w, err := webauthn.New(&webauthn.Config{
		RPID: s.Host, RPDisplayName: name, RPOrigins: []string{s.Origin},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: admin.Ceremony, TimeoutUVD: admin.Ceremony},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: admin.Ceremony, TimeoutUVD: admin.Ceremony},
		},
	})
	if err != nil {
		return fmt.Errorf("the passkeys: %w", err)
	}
	s.webauthn = w
	return nil
}

func (s *Service) log() *slog.Logger {
	if s.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Logger
}

// Authenticate returns who makes a request with the session's secret or the API token; at most one of them is
// given.
func (s *Service) Authenticate(ctx context.Context, session, token string) (admin.Principal, error) {
	switch {
	case token != "":
		if !strings.HasPrefix(token, admin.TokenPrefix) {
			return admin.Principal{}, ErrUnauthenticated
		}
		t, ok, err := s.Store.TokenByHash(ctx, admin.Hash(token))
		if err != nil {
			return admin.Principal{}, err
		}
		if !ok {
			return admin.Principal{}, ErrUnauthenticated
		}
		return admin.Principal{Kind: admin.Token, ID: t.ID, Name: t.Name, Write: t.Write}, nil
	case session != "":
		if !strings.HasPrefix(session, admin.SessionPrefix) {
			return admin.Principal{}, ErrUnauthenticated
		}
		v, ok, err := s.Store.Session(ctx, admin.Hash(session), admin.OperatorIdle)
		if err != nil {
			return admin.Principal{}, err
		}
		if !ok {
			return admin.Principal{}, ErrUnauthenticated
		}
		if v.Kind == admin.Admin {
			return admin.Principal{Kind: admin.Admin, Host: v.Host, Name: v.Name, Write: true}, nil
		}
		return admin.Principal{Kind: admin.Operator, ID: v.Operator, Name: v.Name, Write: true}, nil
	}
	return admin.Principal{}, ErrUnauthenticated
}

// Logout ends a session.
func (s *Service) Logout(ctx context.Context, session string) error {
	if session == "" {
		return nil
	}
	return s.Store.RemoveSession(ctx, admin.Hash(session))
}

// Login is a session that started: its secret goes to the browser in a cookie that scripts cannot read.
type Login struct {
	Secret  string
	Expires time.Time
	Who     admin.Principal
}

func (s *Service) operatorSession(ctx context.Context, o Operator) (Login, error) {
	secret, hash := admin.NewSecret(admin.SessionPrefix)
	if err := s.Store.AddSession(ctx, Session{Hash: hash, Kind: admin.Operator, Operator: o.ID, Name: o.Name}, admin.OperatorSession, admin.OperatorIdle); err != nil {
		return Login{}, err
	}
	return Login{Secret: secret, Expires: time.Now().Add(admin.OperatorSession), Who: admin.Principal{Kind: admin.Operator, ID: o.ID, Name: o.Name, Write: true}}, nil
}

func (s *Service) adminSession(ctx context.Context, host, name string) (Login, error) {
	secret, hash := admin.NewSecret(admin.SessionPrefix)
	if err := s.Store.AddSession(ctx, Session{Hash: hash, Kind: admin.Admin, Host: host, Name: name}, admin.AdminSession, admin.AdminSession); err != nil {
		return Login{}, err
	}
	return Login{Secret: secret, Expires: time.Now().Add(admin.AdminSession), Who: admin.Principal{Kind: admin.Admin, Host: host, Name: name, Write: true}}, nil
}

// asked marks the context as a request of the principal, for the record of changes.
func asked(ctx context.Context, p admin.Principal, action string) context.Context {
	return kernel.Doing(kernel.By(ctx, p.Who()), action)
}

// inSession requires an operator in a session: the operators, their logins and the tokens are not managed with a
// token, so that a leaked token cannot make itself a lasting operator.
func inSession(p admin.Principal) error {
	if p.Kind != admin.Operator {
		return admin.ErrForbidden
	}
	return nil
}

// Enrollment issues the one-time URL with which someone who runs the server becomes an operator (ADR-0009 §2).
func (s *Service) Enrollment(ctx context.Context) (string, error) {
	secret, hash := admin.NewSecret(admin.InvitationPrefix)
	ctx = kernel.Doing(kernel.By(ctx, kernel.Who{Kind: kernel.WhoServer, Name: "startup"}), "invitation.enroll")
	if err := s.Store.AddInvitation(ctx, Invitation{Hash: hash, Kind: EnrollKind}, admin.Enrollment); err != nil {
		return "", err
	}
	return s.Origin + EnrollPath + "#" + secret, nil
}

// Invite issues the URL with which another person becomes an operator, once, within admin.Invitation.
func (s *Service) Invite(ctx context.Context, p admin.Principal, name string) (url string, expires time.Time, err error) {
	if err := inSession(p); err != nil {
		return "", time.Time{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", time.Time{}, fmt.Errorf("%w: a name of 1 to 100 bytes", ErrInput)
	}
	secret, hash := admin.NewSecret(admin.InvitationPrefix)
	if err := s.Store.AddInvitation(asked(ctx, p, "invitation.add"), Invitation{Hash: hash, Kind: InviteKind, Name: name, By: p.ID}, admin.Invitation); err != nil {
		return "", time.Time{}, err
	}
	return s.Origin + EnrollPath + "#" + secret, time.Now().Add(admin.Invitation), nil
}

// Invitation tells what an invitation's secret is for: the name the inviter gave.
func (s *Service) Invitation(ctx context.Context, secret string) (Invitation, error) {
	if !strings.HasPrefix(secret, admin.InvitationPrefix) {
		return Invitation{}, ErrInvitation
	}
	i, ok, err := s.Store.Invitation(ctx, admin.Hash(secret))
	if err != nil {
		return Invitation{}, err
	}
	if !ok {
		return Invitation{}, ErrInvitation
	}
	return i, nil
}

// Operators lists the operators.
func (s *Service) Operators(ctx context.Context, p admin.Principal) ([]Operator, error) {
	if err := p.Operates(false); err != nil {
		return nil, err
	}
	return s.Store.Operators(ctx)
}

// RemoveOperator removes an operator; the last one stays (ADR-0009 §2).
func (s *Service) RemoveOperator(ctx context.Context, p admin.Principal, id string) error {
	if err := inSession(p); err != nil {
		return err
	}
	return s.Store.RemoveOperator(asked(ctx, p, "operator.remove"), id)
}

// Tokens lists the API tokens.
func (s *Service) Tokens(ctx context.Context, p admin.Principal) ([]Token, error) {
	if err := inSession(p); err != nil {
		return nil, err
	}
	return s.Store.Tokens(ctx)
}

// IssueToken issues an API token for the operator: shown once (ADR-0009 §3). ttl 0 is the default.
func (s *Service) IssueToken(ctx context.Context, p admin.Principal, name string, write bool, ttl time.Duration) (string, Token, error) {
	if err := inSession(p); err != nil {
		return "", Token{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", Token{}, fmt.Errorf("%w: a name of 1 to 100 bytes", ErrInput)
	}
	expires, err := admin.TokenExpiry(time.Now(), ttl)
	if err != nil {
		return "", Token{}, fmt.Errorf("%w: %w", ErrInput, err)
	}
	secret, hash := admin.NewSecret(admin.TokenPrefix)
	t := Token{ID: newID(), Hash: hash, Name: name, Write: write, Operator: p.ID, Expires: expires.UTC().Truncate(time.Second)}
	if err := s.Store.AddToken(asked(ctx, p, "token.add"), t); err != nil {
		return "", Token{}, err
	}
	t.Hash = nil
	return secret, t, nil
}

// RevokeToken removes an API token.
func (s *Service) RevokeToken(ctx context.Context, p admin.Principal, id string) error {
	if err := inSession(p); err != nil {
		return err
	}
	return s.Store.RemoveToken(asked(ctx, p, "token.remove"), id)
}

func newID() string { return strings.ToLower(rand.Text()) }

// user is an operator as the passkey library sees them.
type user struct {
	o     Operator
	creds []webauthn.Credential
}

func (u *user) WebAuthnID() []byte                         { return u.o.Handle }
func (u *user) WebAuthnName() string                       { return u.o.Name }
func (u *user) WebAuthnDisplayName() string                { return u.o.Name }
func (u *user) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *Service) userOf(ctx context.Context, o Operator) (*user, error) {
	keys, err := s.Store.Passkeys(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	u := &user{o: o}
	for _, k := range keys {
		var c webauthn.Credential
		if err := json.Unmarshal(k.Data, &c); err != nil {
			return nil, fmt.Errorf("the passkey %q of %s: %w", k.Name, o.ID, err)
		}
		u.creds = append(u.creds, c)
	}
	return u, nil
}

// ceremony is what a login or registration through the browser keeps between its two steps.
type ceremony struct {
	Kind       string               `json:"kind"`
	WebAuthn   webauthn.SessionData `json:"webauthn,omitzero"`
	Invitation []byte               `json:"invitation,omitempty"` // the hash
	Operator   Operator             `json:"operator,omitzero"`
	Handle     []byte               `json:"handle,omitempty"`
	Name       string               `json:"name,omitempty"` // of the passkey
	State      string               `json:"state,omitempty"`
	Nonce      string               `json:"nonce,omitempty"`
	Verifier   string               `json:"verifier,omitempty"`
	Host       string               `json:"host,omitempty"`
	Session    string               `json:"session,omitempty"` // MiAuth's
	Return     string               `json:"return,omitempty"`
}

// The kinds of ceremonies.
const (
	ceremonyPasskeyLogin  = "passkey-login"
	ceremonyPasskeyEnroll = "passkey-enroll"
	ceremonyPasskeyAdd    = "passkey-add"
	ceremonyOIDC          = "oidc"
	ceremonyOAuth         = "server-oauth"
	ceremonyMiAuth        = "server-miauth"
)

func (s *Service) putCeremony(ctx context.Context, c ceremony) (string, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	secret, hash := admin.NewSecret(admin.CeremonyPrefix)
	if err := s.Store.PutCeremony(ctx, hash, data, admin.Ceremony); err != nil {
		return "", err
	}
	return secret, nil
}

func (s *Service) takeCeremony(ctx context.Context, secret, kind string) (ceremony, error) {
	if !strings.HasPrefix(secret, admin.CeremonyPrefix) {
		return ceremony{}, ErrCeremony
	}
	data, ok, err := s.Store.TakeCeremony(ctx, admin.Hash(secret))
	if err != nil {
		return ceremony{}, err
	}
	if !ok {
		return ceremony{}, ErrCeremony
	}
	var c ceremony
	if err := json.Unmarshal(data, &c); err != nil {
		return ceremony{}, err
	}
	if c.Kind != kind {
		return ceremony{}, ErrCeremony
	}
	return c, nil
}

// Ceremony is the first step of a login or registration: options for the browser, and the secret to keep in a
// cookie until the second.
type Ceremony struct {
	Options any
	Secret  string
}

func registration(u *user) []webauthn.RegistrationOption {
	exclude := make([]protocol.CredentialDescriptor, 0, len(u.creds))
	for _, c := range u.creds {
		exclude = append(exclude, c.Descriptor())
	}
	return []webauthn.RegistrationOption{
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired,
		}),
		webauthn.WithExclusions(exclude),
	}
}

func passkeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "passkey"
	}
	if len(name) > 100 {
		return "", fmt.Errorf("%w: a name of at most 100 bytes", ErrInput)
	}
	return name, nil
}

// BeginEnroll starts the registration of a new operator's passkey with an invitation's secret.
func (s *Service) BeginEnroll(ctx context.Context, secret, name, keyName string) (Ceremony, error) {
	inv, err := s.Invitation(ctx, secret)
	if err != nil {
		return Ceremony{}, err
	}
	if name = strings.TrimSpace(name); name == "" {
		name = inv.Name
	}
	if name == "" || len(name) > 100 {
		return Ceremony{}, fmt.Errorf("%w: a name of 1 to 100 bytes", ErrInput)
	}
	if keyName, err = passkeyName(keyName); err != nil {
		return Ceremony{}, err
	}
	o := Operator{ID: newID(), Name: name, Handle: make([]byte, 64)}
	_, _ = rand.Read(o.Handle)
	u := &user{o: o}
	options, session, err := s.webauthn.BeginRegistration(u, registration(u)...)
	if err != nil {
		return Ceremony{}, err
	}
	c, err := s.putCeremony(ctx, ceremony{Kind: ceremonyPasskeyEnroll, WebAuthn: *session, Invitation: admin.Hash(secret), Operator: o, Handle: o.Handle, Name: keyName})
	return Ceremony{Options: options, Secret: c}, err
}

// FinishEnroll keeps the new operator with their passkey and logs them in.
func (s *Service) FinishEnroll(ctx context.Context, secret string, response []byte) (Login, error) {
	c, err := s.takeCeremony(ctx, secret, ceremonyPasskeyEnroll)
	if err != nil {
		return Login{}, err
	}
	o := c.Operator
	o.Handle = c.Handle
	p, err := s.credential(&user{o: o}, c, response)
	if err != nil {
		return Login{}, err
	}
	who := admin.Principal{Kind: admin.Operator, ID: o.ID, Name: o.Name}
	if err := s.Store.AddOperator(asked(ctx, who, "operator.add"), c.Invitation, o, &p, nil); err != nil {
		return Login{}, err
	}
	s.log().InfoContext(ctx, "an operator joined", "operator", o.ID)
	return s.operatorSession(ctx, o)
}

func (s *Service) credential(u *user, c ceremony, response []byte) (Passkey, error) {
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return Passkey{}, fmt.Errorf("%w: %w", ErrCeremony, err)
	}
	cred, err := s.webauthn.CreateCredential(u, c.WebAuthn, parsed)
	if err != nil {
		return Passkey{}, fmt.Errorf("%w: %w", ErrCeremony, err)
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return Passkey{}, err
	}
	return Passkey{ID: cred.ID, Operator: u.o.ID, Name: c.Name, Data: data}, nil
}

// BeginPasskey starts the registration of another passkey of the operator in the session.
func (s *Service) BeginPasskey(ctx context.Context, p admin.Principal, keyName string) (Ceremony, error) {
	if err := inSession(p); err != nil {
		return Ceremony{}, err
	}
	keyName, err := passkeyName(keyName)
	if err != nil {
		return Ceremony{}, err
	}
	o, ok, err := s.Store.Operator(ctx, p.ID)
	if err != nil {
		return Ceremony{}, err
	}
	if !ok {
		return Ceremony{}, ErrUnauthenticated
	}
	u, err := s.userOf(ctx, o)
	if err != nil {
		return Ceremony{}, err
	}
	options, session, err := s.webauthn.BeginRegistration(u, registration(u)...)
	if err != nil {
		return Ceremony{}, err
	}
	c, err := s.putCeremony(ctx, ceremony{Kind: ceremonyPasskeyAdd, WebAuthn: *session, Operator: o, Handle: o.Handle, Name: keyName})
	return Ceremony{Options: options, Secret: c}, err
}

// FinishPasskey keeps the operator's new passkey.
func (s *Service) FinishPasskey(ctx context.Context, p admin.Principal, secret string, response []byte) error {
	c, err := s.takeCeremony(ctx, secret, ceremonyPasskeyAdd)
	if err != nil {
		return err
	}
	if c.Operator.ID != p.ID {
		return ErrCeremony
	}
	o := c.Operator
	o.Handle = c.Handle
	u, err := s.userOf(ctx, o)
	if err != nil {
		return err
	}
	key, err := s.credential(u, c, response)
	if err != nil {
		return err
	}
	return s.Store.AddPasskey(asked(ctx, p, "passkey.add"), key)
}

// PasskeyInfo is what an operator sees of their passkey.
type PasskeyInfo struct {
	ID      string    `json:"id"` // base64url
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	Used    time.Time `json:"used,omitzero"`
}

// Passkeys lists the passkeys of the operator in the session.
func (s *Service) Passkeys(ctx context.Context, p admin.Principal) ([]PasskeyInfo, error) {
	if err := inSession(p); err != nil {
		return nil, err
	}
	keys, err := s.Store.Passkeys(ctx, p.ID)
	out := make([]PasskeyInfo, 0, len(keys))
	for _, k := range keys {
		out = append(out, PasskeyInfo{ID: protocol.URLEncodedBase64(k.ID).String(), Name: k.Name, Created: k.Created, Used: k.Used})
	}
	return out, err
}

// RemovePasskey removes a passkey of the operator in the session; their last way to log in stays.
func (s *Service) RemovePasskey(ctx context.Context, p admin.Principal, id string) error {
	if err := inSession(p); err != nil {
		return err
	}
	var raw protocol.URLEncodedBase64
	if err := raw.UnmarshalJSON([]byte(`"` + id + `"`)); err != nil {
		return ErrNotFound
	}
	return s.Store.RemovePasskey(asked(ctx, p, "passkey.remove"), p.ID, raw)
}

// BeginLogin starts a login with a passkey: the browser offers the operator's passkeys for the relay.
func (s *Service) BeginLogin(ctx context.Context) (Ceremony, error) {
	options, session, err := s.webauthn.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return Ceremony{}, err
	}
	c, err := s.putCeremony(ctx, ceremony{Kind: ceremonyPasskeyLogin, WebAuthn: *session})
	return Ceremony{Options: options, Secret: c}, err
}

// FinishLogin checks the passkey's answer and logs the operator in.
func (s *Service) FinishLogin(ctx context.Context, secret string, response []byte) (Login, error) {
	c, err := s.takeCeremony(ctx, secret, ceremonyPasskeyLogin)
	if err != nil {
		return Login{}, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return Login{}, fmt.Errorf("%w: %w", ErrCeremony, err)
	}
	found, cred, err := s.webauthn.ValidatePasskeyLogin(func(rawID, handle []byte) (webauthn.User, error) {
		o, ok, err := s.Store.OperatorByHandle(ctx, handle)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrUnauthenticated
		}
		return s.userOf(ctx, o)
	}, c.WebAuthn, parsed)
	if err != nil {
		return Login{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	if cred.Authenticator.CloneWarning {
		return Login{}, fmt.Errorf("%w: the passkey's counter went back", ErrUnauthenticated)
	}
	u, ok := found.(*user)
	if !ok {
		return Login{}, ErrUnauthenticated
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return Login{}, err
	}
	if err := s.Store.UsePasskey(ctx, cred.ID, data); err != nil {
		return Login{}, err
	}
	return s.operatorSession(ctx, u.o)
}

// Me is who is logged in, with what they may see.
type Me struct {
	Kind admin.Kind `json:"kind"`
	ID   string     `json:"id,omitempty"`
	Name string     `json:"name"`
	Host string     `json:"host,omitempty"`
	// Write is false for a token that only reads.
	Write bool `json:"write"`
	// OIDC tells whether an OIDC provider is set.
	OIDC bool `json:"oidc"`
}

// MeOf is what the principal sees of themselves.
func (s *Service) MeOf(p admin.Principal) Me {
	return Me{Kind: p.Kind, ID: p.ID, Name: p.Name, Host: p.Host, Write: p.Write, OIDC: s.OIDC != nil}
}
