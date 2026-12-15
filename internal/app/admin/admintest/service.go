// SPDX-License-Identifier: AGPL-3.0-only

package admintest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	app "github.com/mycroblog/relay/internal/app/admin"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/participation"
)

const origin = "https://relay.example"

// newService is a service on the store, for a relay at relay.example.
func newService(t *testing.T, s app.Store) (*app.Service, *Servers, map[string][]string) {
	t.Helper()
	servers := &Servers{}
	txt := map[string][]string{}
	var mu sync.Mutex
	participants := map[string]participation.Approval{
		"masto.example": participation.Accepted, "my.example": participation.Accepted, "miss.example": participation.Pending,
		"gone.example": participation.Rejected,
	}
	svc := &app.Service{Store: s, Host: "relay.example", Origin: origin, Name: "Test relay", Client: servers,
		LookupTXT: func(_ context.Context, name string) ([]string, error) {
			mu.Lock()
			defer mu.Unlock()
			return txt[name], nil
		},
		Participant: func(_ context.Context, host string) (participation.Approval, bool, error) {
			a, ok := participants[host]
			return a, ok, nil
		},
	}
	if err := svc.Init(); err != nil {
		t.Fatal(err)
	}
	return svc, servers, txt
}

// Service runs the procedures of the service on an empty store: the operators' logins with passkeys and OIDC,
// the invitations and tokens, and the logins of the participants' administrators.
func Service(t *testing.T, s app.Store) {
	svc, servers, txt := newService(t, s)
	alice, auth := enroll(t, svc)
	t.Run("passkeys", func(t *testing.T) { passkeys(t, svc, alice, auth) })
	t.Run("tokens", func(t *testing.T) { tokenUse(t, svc, alice) })
	t.Run("oidc", func(t *testing.T) { oidcLogins(t, s, alice) })
	t.Run("servers", func(t *testing.T) { serverLogins(t, svc, servers, txt) })
}

func secretOf(t *testing.T, u string) string {
	t.Helper()
	prefix := origin + app.EnrollPath + "#"
	if !strings.HasPrefix(u, prefix) {
		t.Fatalf("an invitation's URL: %s", u)
	}
	return strings.TrimPrefix(u, prefix)
}

func principal(t *testing.T, svc *app.Service, l app.Login) admin.Principal {
	t.Helper()
	p, err := svc.Authenticate(t.Context(), l.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// enroll makes the first operator with the URL issued at startup.
func enroll(t *testing.T, svc *app.Service) (admin.Principal, *Authenticator) {
	ctx := t.Context()
	u, err := svc.Enrollment(ctx)
	if err != nil {
		t.Fatal(err)
	}
	secret := secretOf(t, u)
	if inv, err := svc.Invitation(ctx, secret); err != nil || inv.Kind != app.EnrollKind {
		t.Fatal(inv, err)
	}
	if _, err := svc.BeginEnroll(ctx, secret, "", "laptop"); !errors.Is(err, app.ErrInput) {
		t.Fatal("an operator without a name:", err)
	}
	c, err := svc.BeginEnroll(ctx, secret, "Alice", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	auth := &Authenticator{Origin: origin}
	login, err := svc.FinishEnroll(ctx, c.Secret, auth.Create(t, c.Options))
	if err != nil {
		t.Fatal(err)
	}
	p := principal(t, svc, login)
	if p.Kind != admin.Operator || p.Name != "Alice" || p.ID == "" || p.Operates(true) != nil {
		t.Fatal(p)
	}
	// The URL is used.
	if _, err := svc.BeginEnroll(ctx, secret, "Mallory", "x"); !errors.Is(err, app.ErrInvitation) {
		t.Fatal("enrolled twice:", err)
	}
	if _, err := svc.FinishEnroll(ctx, c.Secret, (&Authenticator{Origin: origin}).Create(t, c.Options)); !errors.Is(err, app.ErrCeremony) {
		t.Fatal("a ceremony used twice:", err)
	}
	return p, auth
}

func passkeys(t *testing.T, svc *app.Service, alice admin.Principal, auth *Authenticator) {
	ctx := t.Context()
	// A login with the passkey.
	c, err := svc.BeginLogin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	login, err := svc.FinishLogin(ctx, c.Secret, auth.GetAny(t, c.Options))
	if err != nil {
		t.Fatal(err)
	}
	if p := principal(t, svc, login); p.ID != alice.ID {
		t.Fatal(p)
	}
	if err := svc.Logout(ctx, login.Secret); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, login.Secret, ""); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("logged out and in:", err)
	}
	// Another passkey, of an authenticator that counts.
	c, err = svc.BeginPasskey(ctx, alice, "phone")
	if err != nil {
		t.Fatal(err)
	}
	phone := &Authenticator{Origin: origin, Counter: true}
	if err := svc.FinishPasskey(ctx, alice, c.Secret, phone.Create(t, c.Options)); err != nil {
		t.Fatal(err)
	}
	keys, err := svc.Passkeys(ctx, alice)
	if err != nil || len(keys) != 2 || keys[0].Name != "laptop" || keys[1].Name != "phone" || keys[0].Used.IsZero() {
		t.Fatal(keys, err)
	}
	for range 2 {
		c, _ = svc.BeginLogin(ctx)
		if _, err := svc.FinishLogin(ctx, c.Secret, phone.GetAny(t, c.Options)); err != nil {
			t.Fatal(err)
		}
	}
	// A clone: its counter went back.
	phone.Rewind()
	c, _ = svc.BeginLogin(ctx)
	if _, err := svc.FinishLogin(ctx, c.Secret, phone.GetAny(t, c.Options)); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("a clone logged in:", err)
	}
	// An unknown passkey, and an answer to another challenge.
	stranger := &Authenticator{Origin: origin}
	stranger.Create(t, map[string]any{"publicKey": map[string]any{"rp": map[string]any{"id": "relay.example"},
		"user": map[string]any{"id": b64([]byte("someone"))}, "challenge": b64([]byte("c"))}})
	c, _ = svc.BeginLogin(ctx)
	if _, err := svc.FinishLogin(ctx, c.Secret, stranger.GetAny(t, c.Options)); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("a stranger logged in:", err)
	}
	c, _ = svc.BeginLogin(ctx)
	other, _ := svc.BeginLogin(ctx)
	if _, err := svc.FinishLogin(ctx, c.Secret, auth.GetAny(t, other.Options)); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("an answer to another challenge:", err)
	}
	// An answer from another origin.
	evil := *auth
	evil.Origin = "https://evil.example"
	c, _ = svc.BeginLogin(ctx)
	if _, err := svc.FinishLogin(ctx, c.Secret, evil.GetAny(t, c.Options)); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("another origin:", err)
	}
	if err := svc.RemovePasskey(ctx, alice, keys[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemovePasskey(ctx, alice, keys[0].ID); !errors.Is(err, app.ErrLastLogin) {
		t.Fatal("removed the last passkey:", err)
	}
}

func tokenUse(t *testing.T, svc *app.Service, alice admin.Principal) {
	ctx := t.Context()
	if _, _, err := svc.IssueToken(ctx, alice, "cli", false, admin.TokenMax*2); !errors.Is(err, app.ErrInput) {
		t.Fatal("a token of two years:", err)
	}
	secret, tok, err := svc.IssueToken(ctx, alice, "cli", false, 0)
	if err != nil || !strings.HasPrefix(secret, admin.TokenPrefix) || tok.Hash != nil {
		t.Fatal(tok, err)
	}
	p, err := svc.Authenticate(ctx, "", secret)
	if err != nil || p.Kind != admin.Token || p.Write || p.Operates(false) != nil || p.Operates(true) == nil {
		t.Fatal(p, err)
	}
	// A token manages no operators, logins or tokens.
	if _, _, err := svc.IssueToken(ctx, p, "more", true, 0); !errors.Is(err, admin.ErrForbidden) {
		t.Fatal(err)
	}
	if _, _, err := svc.Invite(ctx, p, "Mallory"); !errors.Is(err, admin.ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, "", "relay_tok_nothing"); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal(err)
	}
	if err := svc.RevokeToken(ctx, alice, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, "", secret); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("a revoked token:", err)
	}
	// Bob comes with an invitation, and Alice removes him.
	u, _, err := svc.Invite(ctx, alice, "Bob")
	if err != nil {
		t.Fatal(err)
	}
	c, err := svc.BeginEnroll(ctx, secretOf(t, u), "", "key")
	if err != nil {
		t.Fatal(err)
	}
	login, err := svc.FinishEnroll(ctx, c.Secret, (&Authenticator{Origin: origin}).Create(t, c.Options))
	if err != nil {
		t.Fatal(err)
	}
	bob := principal(t, svc, login)
	if bob.Name != "Bob" {
		t.Fatal(bob)
	}
	if ops, err := svc.Operators(ctx, alice); err != nil || len(ops) != 2 {
		t.Fatal(ops, err)
	}
	if err := svc.RemoveOperator(ctx, alice, bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, login.Secret, ""); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("a removed operator's session:", err)
	}
	if err := svc.RemoveOperator(ctx, alice, alice.ID); !errors.Is(err, app.ErrLastOperator) {
		t.Fatal(err)
	}
}

func oidcLogins(t *testing.T, s app.Store, alice admin.Principal) {
	ctx := t.Context()
	idp := NewProvider(t)
	svc, _, _ := newService(t, s)
	if _, _, err := svc.BeginOIDC(ctx, app.OIDCLogin, "", admin.Principal{}); !errors.Is(err, app.ErrNoOIDC) {
		t.Fatal(err)
	}
	svc.OIDC = &app.OIDC{Issuer: idp.URL, ClientID: "relay", ClientSecret: "secret", HTTP: idp.Client()}
	through := func(purpose, invitation string, p admin.Principal, subject string) (app.OIDCResult, error) {
		t.Helper()
		redirect, secret, err := svc.BeginOIDC(ctx, purpose, invitation, p)
		if err != nil {
			t.Fatal(err)
		}
		back := idp.Authorize(t, redirect, subject)
		return svc.FinishOIDC(ctx, secret, back.Get("state"), back.Get("code"))
	}
	// Only a registered operator comes in.
	if _, err := through(app.OIDCLogin, "", admin.Principal{}, "alice-sub"); !errors.Is(err, app.ErrUnauthenticated) {
		t.Fatal("a stranger logged in:", err)
	}
	if r, err := through(app.OIDCLink, "", alice, "alice-sub"); err != nil || r.Login != nil {
		t.Fatal(r, err)
	}
	r, err := through(app.OIDCLogin, "", admin.Principal{}, "alice-sub")
	if err != nil || r.Login == nil || r.Login.Who.ID != alice.ID {
		t.Fatal(r, err)
	}
	ids, err := svc.Identities(ctx, alice)
	if err != nil || len(ids) != 1 || ids[0].Issuer != idp.URL || ids[0].Subject != "alice-sub" {
		t.Fatal(ids, err)
	}
	// Carol comes with an invitation and her account.
	u, _, err := svc.Invite(ctx, alice, "Carol")
	if err != nil {
		t.Fatal(err)
	}
	r, err = through(app.OIDCEnroll, secretOf(t, u), admin.Principal{}, "carol-sub")
	if err != nil || r.Login == nil || r.Login.Who.Name != "Carol" {
		t.Fatal(r, err)
	}
	if r, err := through(app.OIDCLogin, "", admin.Principal{}, "carol-sub"); err != nil || r.Login.Who.Name != "Carol" {
		t.Fatal(r, err)
	}
	// The state must match, and a ceremony ends once.
	redirect, secret, err := svc.BeginOIDC(ctx, app.OIDCLogin, "", admin.Principal{})
	if err != nil {
		t.Fatal(err)
	}
	back := idp.Authorize(t, redirect, "alice-sub")
	if _, err := svc.FinishOIDC(ctx, secret, "other", back.Get("code")); !errors.Is(err, app.ErrCeremony) {
		t.Fatal(err)
	}
	if _, err := svc.FinishOIDC(ctx, secret, back.Get("state"), back.Get("code")); !errors.Is(err, app.ErrCeremony) {
		t.Fatal(err)
	}
	if err := svc.RemoveIdentity(ctx, alice, idp.URL, "alice-sub"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveOperator(ctx, alice, r.Login.Who.ID); err != nil {
		t.Fatal(err)
	}
}

// mastodon makes host answer as a server of the Mastodon API whose account, behind the token, is account.
func mastodon(servers *Servers, host string, meta map[string]any, account string) *int {
	base := "https://" + host
	registrations := new(int)
	servers.Handle(http.MethodGet, base+"/api/v1/instance", func(outbound.Request) (int, string) { return 200, `{"uri":"` + host + `"}` })
	if meta != nil {
		b, _ := json.Marshal(meta)
		servers.Handle(http.MethodGet, base+"/.well-known/oauth-authorization-server", func(outbound.Request) (int, string) { return 200, string(b) })
	}
	register := func(outbound.Request) (int, string) {
		*registrations++
		return 200, `{"client_id":"cid","client_secret":"csecret"}`
	}
	servers.Handle(http.MethodPost, base+"/api/v1/apps", register)
	servers.Handle(http.MethodPost, base+"/oauth/register", func(r outbound.Request) (int, string) {
		*registrations++
		var v map[string]any
		_ = json.Unmarshal(r.Body, &v)
		if v["token_endpoint_auth_method"] != "none" {
			return 400, `{}`
		}
		return 201, `{"client_id":"public"}`
	})
	servers.Handle(http.MethodPost, base+"/oauth/token", func(r outbound.Request) (int, string) {
		f := form(r)
		if f.Get("code") != "the-code" || f.Get("redirect_uri") != origin+app.ServerCallbackPath {
			return 400, `{"error":"invalid_grant"}`
		}
		if f.Get("client_id") == "public" && f.Get("code_verifier") == "" {
			return 400, `{"error":"invalid_grant"}`
		}
		return 200, `{"access_token":"the-token"}`
	})
	servers.Handle(http.MethodGet, base+"/api/v1/accounts/verify_credentials", func(r outbound.Request) (int, string) {
		if r.Header.Get("Authorization") != "Bearer the-token" {
			return 401, `{}`
		}
		return 200, account
	})
	servers.Handle(http.MethodPost, base+"/oauth/revoke", func(outbound.Request) (int, string) { return 200, `{}` })
	return registrations
}

func serverLogins(t *testing.T, svc *app.Service, servers *Servers, txt map[string][]string) {
	ctx := t.Context()
	if _, err := svc.BeginServerLogin(ctx, "gone.example", app.ByAccount); !errors.Is(err, app.ErrNotParticipant) {
		t.Fatal("a refused server:", err)
	}
	if _, err := svc.BeginServerLogin(ctx, "nobody.example", app.ByDomain); !errors.Is(err, app.ErrNotParticipant) {
		t.Fatal("a stranger:", err)
	}
	back := func(l app.ServerLogin, extra url.Values) (app.Login, error) {
		t.Helper()
		u, err := url.Parse(l.Redirect)
		if err != nil {
			t.Fatal(err)
		}
		q := url.Values{"code": {"the-code"}, "state": {u.Query().Get("state")}}
		for k, v := range extra {
			q[k] = v
		}
		return svc.FinishServerLogin(ctx, l.Secret, q)
	}

	// Mastodon: registered with /api/v1/apps, asked for profile.
	owner := `{"username":"owner","role":{"name":"Owner","permissions":"8388607"}}`
	account := owner
	registrations := mastodon(servers, "masto.example", map[string]any{"scopes_supported": []string{"read", "profile"},
		"code_challenge_methods_supported": []string{"S256"}, "app_registration_endpoint": "https://masto.example/api/v1/apps"}, `placeholder`)
	servers.Handle(http.MethodGet, "https://masto.example/api/v1/accounts/verify_credentials", func(r outbound.Request) (int, string) {
		if r.Header.Get("Authorization") != "Bearer the-token" {
			return 401, `{}`
		}
		return 200, account
	})
	l, err := svc.BeginServerLogin(ctx, "https://Masto.example/", app.ByAccount)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(l.Redirect)
	if u.Host != "masto.example" || u.Path != "/oauth/authorize" || u.Query().Get("scope") != "profile" || u.Query().Get("client_id") != "cid" ||
		u.Query().Get("code_challenge") == "" || u.Query().Get("redirect_uri") != origin+app.ServerCallbackPath {
		t.Fatal(l.Redirect)
	}
	login, err := back(l, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := principal(t, svc, login)
	if p.Kind != admin.Admin || p.Host != "masto.example" || p.Name != "owner@masto.example" ||
		p.Administers("masto.example", true) != nil || p.Administers("my.example", false) == nil || p.Operates(false) == nil {
		t.Fatal(p)
	}
	if !strings.Contains(strings.Join(servers.Calls, "\n"), "POST https://masto.example/oauth/revoke") {
		t.Fatal("the token was kept:", servers.Calls)
	}
	// A moderator is not the administrator; and the client is registered once.
	account = `{"username":"mod","role":{"name":"Moderator","permissions":"1308"}}`
	l, err = svc.BeginServerLogin(ctx, "masto.example", app.ByAccount)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := back(l, nil); !errors.Is(err, app.ErrNotAdministrator) {
		t.Fatal("a moderator:", err)
	}
	if *registrations != 1 {
		t.Fatalf("registered %d times", *registrations)
	}
	// A wrong state.
	l, _ = svc.BeginServerLogin(ctx, "masto.example", app.ByAccount)
	if _, err := back(l, url.Values{"state": {"other"}}); !errors.Is(err, app.ErrCeremony) {
		t.Fatal(err)
	}

	// my: a public client of RFC 7591 with PKCE, asked for read:accounts.
	mastodon(servers, "my.example", map[string]any{"scopes_supported": []string{"read", "read:accounts"},
		"registration_endpoint": "https://my.example/oauth/register"},
		`{"username":"poster","permissions":["manage_reports","manage_roles"]}`)
	l, err = svc.BeginServerLogin(ctx, "my.example", app.ByAccount)
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := url.Parse(l.Redirect); u.Query().Get("scope") != "read:accounts" || u.Query().Get("client_id") != "public" || u.Query().Get("code_challenge") == "" {
		t.Fatal(l.Redirect)
	}
	if login, err := back(l, nil); err != nil || login.Who.Host != "my.example" {
		t.Fatal(login, err)
	}

	// Misskey: MiAuth.
	// The check shows the user as others see them, without isAdmin; the user's own i has it.
	approved := `{"ok":true,"token":"mi-token","user":{"username":"root"}}`
	isAdmin, revoked := true, 0
	withToken := func(f func() (int, string)) func(outbound.Request) (int, string) {
		return func(r outbound.Request) (int, string) {
			var b struct{ I string }
			if json.Unmarshal(r.Body, &b) != nil || b.I != "mi-token" {
				return 401, `{}`
			}
			return f()
		}
	}
	servers.Handle(http.MethodPost, "https://miss.example/api/i", withToken(func() (int, string) {
		return 200, fmt.Sprintf(`{"username":"root","isAdmin":%t}`, isAdmin)
	}))
	servers.Handle(http.MethodPost, "https://miss.example/api/i/revoke-token", withToken(func() (int, string) { revoked++; return 204, "" }))
	l, err = svc.BeginServerLogin(ctx, "miss.example", app.ByAccount)
	if err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(l.Redirect)
	session := strings.TrimPrefix(u.Path, "/miauth/")
	if u.Host != "miss.example" || session == u.Path || u.Query().Get("permission") != admin.MiAuthPermission ||
		u.Query().Get("callback") != origin+app.ServerCallbackPath {
		t.Fatal(l.Redirect)
	}
	servers.Handle(http.MethodPost, "https://miss.example/api/miauth/"+session+"/check", func(outbound.Request) (int, string) { return 200, approved })
	if _, err := svc.FinishServerLogin(ctx, l.Secret, url.Values{"session": {"other"}}); !errors.Is(err, app.ErrCeremony) {
		t.Fatal(err)
	}
	again := func() (string, string) {
		t.Helper()
		l, err := svc.BeginServerLogin(ctx, "miss.example", app.ByAccount)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(l.Redirect)
		session := strings.TrimPrefix(u.Path, "/miauth/")
		servers.Handle(http.MethodPost, "https://miss.example/api/miauth/"+session+"/check", func(outbound.Request) (int, string) { return 200, approved })
		return l.Secret, session
	}
	isAdmin = false
	secret, session := again()
	if _, err := svc.FinishServerLogin(ctx, secret, url.Values{"session": {session}}); !errors.Is(err, app.ErrNotAdministrator) || revoked != 1 {
		t.Fatalf("a user that is no administrator: %v, %d tokens revoked", err, revoked)
	}
	isAdmin = true
	secret, session = again()
	if login, err := svc.FinishServerLogin(ctx, secret, url.Values{"session": {session}}); err != nil || login.Who.Host != "miss.example" || login.Who.Name != "root@miss.example" {
		t.Fatal(login, err)
	}

	// A domain, by DNS and by the file.
	l, err = svc.BeginServerLogin(ctx, "masto.example", app.ByDomain)
	if err != nil {
		t.Fatal(err)
	}
	if l.Name != "_mycroblog-relay.masto.example" || l.URL != "https://masto.example/.well-known/mycroblog-relay/relay.example.txt" || l.Value == "" {
		t.Fatal(l)
	}
	if _, err := svc.CheckDomain(ctx, "masto.example"); !errors.Is(err, app.ErrProof) {
		t.Fatal("not published:", err)
	}
	txt["_mycroblog-relay.masto.example"] = []string{"something else", l.Value}
	if login, err := svc.CheckDomain(ctx, "masto.example"); err != nil || login.Who.Host != "masto.example" {
		t.Fatal(login, err)
	}
	l, _ = svc.BeginServerLogin(ctx, "my.example", app.ByDomain)
	servers.Handle(http.MethodGet, l.URL, func(outbound.Request) (int, string) { return 200, l.Value + "\n" })
	if login, err := svc.CheckDomain(ctx, "my.example"); err != nil || login.Who.Host != "my.example" {
		t.Fatal(login, err)
	}
}
