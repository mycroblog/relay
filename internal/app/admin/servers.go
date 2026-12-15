// SPDX-License-Identifier: AGPL-3.0-only

package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/participation"
)

// The ways a participant's administrator shows that they are one (ADR-0009 §4).
const (
	ByDomain  = "domain"  // publish a value in DNS or at the host
	ByAccount = "account" // log in with the server's administrator account
)

// ServerLogin is the first step of a login of a participant's administrator: where to send the browser for an
// account, what to publish for a domain.
type ServerLogin struct {
	// Redirect and Secret: the server's login screen, and the secret to keep in a cookie until it sends back.
	Redirect, Secret string
	// Name, URL and Value: publish Value as a TXT record of Name, or as the file at URL (ADR-0009 §4).
	Name, URL, Value string
	Expires          time.Time
}

func (s *Service) participates(ctx context.Context, host string) error {
	if s.Participant == nil {
		return ErrNotParticipant
	}
	a, found, err := s.Participant(ctx, host)
	if err != nil {
		return err
	}
	if !found || (a != participation.Accepted && a != participation.Pending) {
		return ErrNotParticipant
	}
	return nil
}

// hostOf normalizes a host that someone typed: no scheme, no path, lower case.
func hostOf(h string) (string, error) {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
	h = strings.TrimSuffix(h, "/")
	if h == "" || strings.ContainsAny(h, "/?#@ ") || len(h) > 253 {
		return "", fmt.Errorf("%w: a host name", ErrInput)
	}
	return h, nil
}

// BeginServerLogin starts the login of a participant's administrator of host, by domain or by account. Only
// the administrators of the servers that participate or asked to may log in (ADR-0009 §4).
func (s *Service) BeginServerLogin(ctx context.Context, host, by string) (ServerLogin, error) {
	host, err := hostOf(host)
	if err != nil {
		return ServerLogin{}, err
	}
	if err := s.participates(ctx, host); err != nil {
		return ServerLogin{}, err
	}
	switch by {
	case ByDomain:
		value := "mycroblog-relay=" + strings.ToLower(rand.Text())
		if err := s.Store.PutProof(ctx, host, value, admin.DomainProof); err != nil {
			return ServerLogin{}, err
		}
		return ServerLogin{Name: admin.ProofName(host), URL: admin.ProofURL(host, s.Host), Value: value, Expires: time.Now().Add(admin.DomainProof)}, nil
	case ByAccount:
		if s.mastodonAPI(ctx, host) {
			return s.beginOAuth(ctx, host)
		}
		return s.beginMiAuth(ctx, host)
	}
	return ServerLogin{}, fmt.Errorf("%w: by %q", ErrInput, by)
}

// CheckDomain looks for the value published for host, and logs its administrator in when it is there.
func (s *Service) CheckDomain(ctx context.Context, host string) (Login, error) {
	host, err := hostOf(host)
	if err != nil {
		return Login{}, err
	}
	if err := s.participates(ctx, host); err != nil {
		return Login{}, err
	}
	value, ok, err := s.Store.Proof(ctx, host)
	if err != nil {
		return Login{}, err
	}
	if !ok {
		return Login{}, ErrCeremony
	}
	var published []string
	if s.LookupTXT != nil {
		if txt, err := s.LookupTXT(ctx, admin.ProofName(host)); err == nil {
			published = append(published, txt...)
		}
	}
	if !admin.ProofHolds(published, value) {
		if body, err := s.get(ctx, admin.ProofURL(host, s.Host), "text/plain", 1024); err == nil {
			published = append(published, string(body))
		}
	}
	if !admin.ProofHolds(published, value) {
		return Login{}, ErrProof
	}
	s.log().InfoContext(ctx, "a participant's administrator logged in", "host", host, "by", ByDomain)
	return s.adminSession(ctx, host, host)
}

func (s *Service) do(ctx context.Context, method, raw string, header http.Header, body []byte, maxBody int64) (*outbound.Response, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if header == nil {
		header = http.Header{}
	}
	return s.Client.Do(ctx, outbound.Request{Purpose: outbound.Fetch, Method: method, URL: u, Header: header, Body: body, MaxBody: maxBody})
}

// get returns the body of a GET that answered 200.
func (s *Service) get(ctx context.Context, raw, accept string, maxBody int64) ([]byte, error) {
	r, err := s.do(ctx, http.MethodGet, raw, http.Header{"Accept": {accept}}, nil, maxBody)
	if err != nil {
		return nil, err
	}
	if r.Status != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", raw, r.Status)
	}
	return r.Body, nil
}

// call sends JSON or a form and reads JSON back into v.
func (s *Service) call(ctx context.Context, method, raw string, body, v any) error {
	header := http.Header{"Accept": {"application/json"}}
	var b []byte
	switch body := body.(type) {
	case nil:
	case url.Values:
		b = []byte(body.Encode())
		header.Set("Content-Type", "application/x-www-form-urlencoded")
	default:
		var err error
		if b, err = json.Marshal(body); err != nil {
			return err
		}
		header.Set("Content-Type", "application/json")
	}
	r, err := s.do(ctx, method, raw, header, b, 1<<20)
	if err != nil {
		return err
	}
	if r.Status < 200 || r.Status > 299 {
		return fmt.Errorf("%s answered %d: %s", raw, r.Status, r.Snippet())
	}
	if v == nil {
		return nil
	}
	if err := json.Unmarshal(r.Body, v); err != nil {
		return fmt.Errorf("%s: %w", raw, err)
	}
	return nil
}

// mastodonAPI reports whether the server offers the Mastodon API: Mastodon, Akkoma, GoToSocial and my do;
// Misskey does not, and is asked with MiAuth.
func (s *Service) mastodonAPI(ctx context.Context, host string) bool {
	var v map[string]any
	return s.call(ctx, http.MethodGet, "https://"+host+"/api/v1/instance", nil, &v) == nil && len(v) > 0
}

// metadata is what the relay reads of a server's OAuth metadata (RFC 8414).
type metadata struct {
	Issuer          string   `json:"issuer"`
	Authorize       string   `json:"authorization_endpoint"`
	Token           string   `json:"token_endpoint"`
	Revoke          string   `json:"revocation_endpoint"`
	Registration    string   `json:"registration_endpoint"`     // RFC 7591: my
	AppRegistration string   `json:"app_registration_endpoint"` // Mastodon's /api/v1/apps
	Scopes          []string `json:"scopes_supported"`
	Challenges      []string `json:"code_challenge_methods_supported"`
}

// sameHost keeps an endpoint of the metadata only on the server itself.
func sameHost(raw, host, fallback string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != host {
		return fallback
	}
	return raw
}

func (s *Service) redirect() string { return s.Origin + ServerCallbackPath }

// client returns the relay's OAuth client at the server, registered once.
func (s *Service) client(ctx context.Context, host string) (Client, error) {
	c, ok, err := s.Store.Client(ctx, host, s.redirect())
	if err != nil || ok {
		return c, err
	}
	base := "https://" + host
	var m metadata
	if err := s.call(ctx, http.MethodGet, base+"/.well-known/oauth-authorization-server", nil, &m); err != nil {
		m = metadata{} // Akkoma and GoToSocial publish none
	}
	c = Client{Host: host, Redirect: s.redirect(), Scope: admin.Scope(m.Scopes),
		AuthorizeURL: sameHost(m.Authorize, host, base+"/oauth/authorize"), TokenURL: sameHost(m.Token, host, base+"/oauth/token"),
		RevokeURL: sameHost(m.Revoke, host, base+"/oauth/revoke"), PKCE: slices.Contains(m.Challenges, "S256")}
	name := s.Name
	if name == "" {
		name = s.Host
	}
	var reg struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	if r := sameHost(m.Registration, host, ""); r != "" {
		// A public client with PKCE (RFC 7591).
		if err := s.call(ctx, http.MethodPost, r, map[string]any{"client_name": name, "redirect_uris": []string{c.Redirect},
			"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code"}, "response_types": []string{"code"},
			"scope": c.Scope, "client_uri": s.Origin}, &reg); err != nil {
			return Client{}, fmt.Errorf("the registration at %s: %w", host, err)
		}
		c.PKCE = true
	} else {
		apps := sameHost(m.AppRegistration, host, base+"/api/v1/apps")
		if err := s.call(ctx, http.MethodPost, apps, map[string]any{"client_name": name, "redirect_uris": c.Redirect,
			"scopes": c.Scope, "website": s.Origin}, &reg); err != nil {
			return Client{}, fmt.Errorf("the registration at %s: %w", host, err)
		}
	}
	if reg.ID == "" {
		return Client{}, fmt.Errorf("the registration at %s gave no client", host)
	}
	c.ClientID, c.Secret = reg.ID, reg.Secret
	return c, s.Store.PutClient(ctx, c)
}

func (s *Service) beginOAuth(ctx context.Context, host string) (ServerLogin, error) {
	c, err := s.client(ctx, host)
	if err != nil {
		return ServerLogin{}, err
	}
	cer := ceremony{Kind: ceremonyOAuth, Host: host, State: strings.ToLower(rand.Text())}
	q := url.Values{"client_id": {c.ClientID}, "redirect_uri": {c.Redirect}, "response_type": {"code"}, "scope": {c.Scope}, "state": {cer.State}}
	if c.PKCE {
		cer.Verifier = rand.Text() + rand.Text()
		sum := sha256.Sum256([]byte(cer.Verifier))
		q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		q.Set("code_challenge_method", "S256")
	}
	secret, err := s.putCeremony(ctx, cer)
	if err != nil {
		return ServerLogin{}, err
	}
	return ServerLogin{Redirect: c.AuthorizeURL + "?" + q.Encode(), Secret: secret}, nil
}

func (s *Service) beginMiAuth(ctx context.Context, host string) (ServerLogin, error) {
	cer := ceremony{Kind: ceremonyMiAuth, Host: host, Session: newUUID()}
	secret, err := s.putCeremony(ctx, cer)
	if err != nil {
		return ServerLogin{}, err
	}
	name := s.Name
	if name == "" {
		name = s.Host
	}
	q := url.Values{"name": {name}, "callback": {s.redirect()}, "permission": {admin.MiAuthPermission}}
	return ServerLogin{Redirect: "https://" + host + "/miauth/" + cer.Session + "?" + q.Encode(), Secret: secret}, nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// FinishServerLogin ends the login of a participant's administrator with what their server sent back: the
// code of OAuth, or the session of MiAuth. It reads the account with the token, keeps nothing of it, and logs
// the administrator in when the account has full authority over its server (ADR-0009 §4).
func (s *Service) FinishServerLogin(ctx context.Context, secret string, query url.Values) (Login, error) {
	if !strings.HasPrefix(secret, admin.CeremonyPrefix) {
		return Login{}, ErrCeremony
	}
	data, ok, err := s.Store.TakeCeremony(ctx, admin.Hash(secret))
	if err != nil {
		return Login{}, err
	}
	if !ok {
		return Login{}, ErrCeremony
	}
	var c ceremony
	if err := json.Unmarshal(data, &c); err != nil {
		return Login{}, err
	}
	var isAdmin bool
	var name string
	switch c.Kind {
	case ceremonyOAuth:
		isAdmin, name, err = s.finishOAuth(ctx, c, query)
	case ceremonyMiAuth:
		isAdmin, name, err = s.finishMiAuth(ctx, c, query)
	default:
		return Login{}, ErrCeremony
	}
	if err != nil {
		return Login{}, err
	}
	if !isAdmin {
		return Login{}, ErrNotAdministrator
	}
	if err := s.participates(ctx, c.Host); err != nil {
		return Login{}, err
	}
	s.log().InfoContext(ctx, "a participant's administrator logged in", "host", c.Host, "by", c.Kind)
	return s.adminSession(ctx, c.Host, name+"@"+c.Host)
}

func (s *Service) finishOAuth(ctx context.Context, c ceremony, query url.Values) (bool, string, error) {
	if query.Get("state") != c.State || query.Get("code") == "" {
		return false, "", ErrCeremony
	}
	cl, ok, err := s.Store.Client(ctx, c.Host, s.redirect())
	if err != nil {
		return false, "", err
	}
	if !ok {
		return false, "", ErrCeremony
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {query.Get("code")}, "redirect_uri": {cl.Redirect}, "client_id": {cl.ClientID}}
	if cl.Secret != "" {
		form.Set("client_secret", cl.Secret)
	}
	if c.Verifier != "" {
		form.Set("code_verifier", c.Verifier)
	}
	var tok struct {
		Token string `json:"access_token"`
	}
	if err := s.call(ctx, http.MethodPost, cl.TokenURL, form, &tok); err != nil {
		return false, "", fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	if tok.Token == "" {
		return false, "", fmt.Errorf("%w: no token", ErrUnauthenticated)
	}
	defer s.revoke(context.WithoutCancel(ctx), cl, tok.Token)
	r, err := s.do(ctx, http.MethodGet, "https://"+c.Host+"/api/v1/accounts/verify_credentials",
		http.Header{"Accept": {"application/json"}, "Authorization": {"Bearer " + tok.Token}}, nil, 1<<20)
	if err != nil {
		return false, "", err
	}
	if r.Status != http.StatusOK {
		return false, "", fmt.Errorf("%w: verify_credentials answered %d", ErrUnauthenticated, r.Status)
	}
	return admin.MastodonAdministrator(r.Body)
}

// revoke gives the token back: the relay keeps none (ADR-0009 §4). A failure only leaves a token that reads.
func (s *Service) revoke(ctx context.Context, cl Client, token string) {
	if cl.RevokeURL == "" {
		return
	}
	form := url.Values{"token": {token}, "client_id": {cl.ClientID}}
	if cl.Secret != "" {
		form.Set("client_secret", cl.Secret)
	}
	if err := s.call(ctx, http.MethodPost, cl.RevokeURL, form, nil); err != nil {
		s.log().InfoContext(ctx, "the token was not revoked", "host", cl.Host, "error", err)
	}
}

func (s *Service) finishMiAuth(ctx context.Context, c ceremony, query url.Values) (bool, string, error) {
	if query.Get("session") != c.Session {
		return false, "", ErrCeremony
	}
	base := "https://" + c.Host + "/api/"
	var check struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	if err := s.call(ctx, http.MethodPost, base+"miauth/"+c.Session+"/check", map[string]any{}, &check); err != nil {
		return false, "", fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	if !check.OK || check.Token == "" {
		return false, "", errors.Join(ErrUnauthenticated, errors.New("MiAuth was not approved"))
	}
	// The token revokes itself. Versions that keep that from applications leave a token that reads the account.
	defer func() {
		ctx := context.WithoutCancel(ctx)
		if err := s.call(ctx, http.MethodPost, base+"i/revoke-token", map[string]any{"i": check.Token, "token": check.Token}, nil); err != nil {
			s.log().InfoContext(ctx, "a participant's token was not revoked", "host", c.Host, "error", err)
		}
	}()
	// The check tells who approved as others see them, without isAdmin: only the user's own i has it.
	var user json.RawMessage
	if err := s.call(ctx, http.MethodPost, base+"i", map[string]any{"i": check.Token}, &user); err != nil {
		return false, "", fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	}
	return admin.MisskeyAdministrator(user)
}
