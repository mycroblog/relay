//go:build interop

package interop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const callback = "https://" + relayHost + "/login/callback"

var (
	formTag   = regexp.MustCompile(`(?s)<form[^>]*>.*?</form>`)
	hiddenTag = regexp.MustCompile(`<input[^>]*type="hidden"[^>]*>`)
	nameAttr  = regexp.MustCompile(`\bname="([^"]*)"`)
	valueAttr = regexp.MustCompile(`\bvalue="([^"]*)"`)
)

// hidden reads the hidden fields of the first form of a page.
func hidden(page string) url.Values {
	v := url.Values{}
	for _, in := range hiddenTag.FindAllString(formTag.FindString(page), -1) {
		n, val := nameAttr.FindStringSubmatch(in), valueAttr.FindStringSubmatch(in)
		if n != nil && val != nil {
			v.Add(html.UnescapeString(n[1]), html.UnescapeString(val[1]))
		}
	}
	return v
}

// oauthApp is a client registered at a server, as the relay will register itself.
type oauthApp struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
}

// register registers with Mastodon's API.
func register(ctx context.Context, host, scope string) (oauthApp, error) {
	var app oauthApp
	err := api(ctx, e.client, "", http.MethodPost, "https://"+host+"/api/v1/apps",
		map[string]string{"client_name": "relay", "redirect_uris": callback, "scopes": scope}, &app)
	return app, err
}

func authorizeURL(host, scope string, app oauthApp, extra url.Values) string {
	q := url.Values{"client_id": {app.ID}, "redirect_uri": {callback}, "response_type": {"code"}, "scope": {scope}, "state": {"s"}}
	for k, v := range extra {
		q[k] = v
	}
	return "https://" + host + "/oauth/authorize?" + q.Encode()
}

// exchange turns the code of the redirect to the relay into a token.
func exchange(ctx context.Context, host string, app oauthApp, location *url.URL, extra url.Values) (string, error) {
	if location == nil || !strings.HasPrefix(location.String(), callback+"?") {
		return "", fmt.Errorf("not sent back to the relay but to %v", location)
	}
	cd, err := code(location)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {app.ID}, "redirect_uri": {callback}, "code": {cd}}
	if app.Secret != "" {
		form.Set("client_secret", app.Secret)
	}
	for k, v := range extra {
		form[k] = v
	}
	b, err := newBrowser(e.client)
	if err != nil {
		return "", err
	}
	_, page, err := b.do(ctx, "https://"+host+"/oauth/token", form)
	if err != nil {
		return "", err
	}
	var t struct {
		Token string `json:"access_token"`
	}
	return t.Token, json.Unmarshal([]byte(page), &t)
}

// steps is a browser that stops at the first error.
type steps struct {
	ctx context.Context
	b   *browser
	err error
}

func (s *steps) do(u string, form url.Values) (*url.URL, string) {
	if s.err != nil {
		return nil, ""
	}
	l, page, err := s.b.do(s.ctx, u, form)
	s.err = err
	return l, page
}

func browse(ctx context.Context) (*steps, error) {
	b, err := newBrowser(e.client)
	return &steps{ctx: ctx, b: b}, err
}

// approve walks through the server's screens as its administrator poster, from the address where the relay sends
// the browser, and returns where the server sends it back.
type approve func(ctx context.Context, authorize string) (*url.URL, error)

// approvals are the screens of each server that offers OAuth.
var approvals = map[string]approve{
	"mastodon": approveMastodon("mastodon", "mastodon.test"), "open": approveMastodon("open", "open.test"),
	"akkoma": approveAkkoma, "gotosocial": approveGoToSocial, "my": approveMy,
}

func approveMastodon(service, host string) approve {
	return func(ctx context.Context, authorize string) (*url.URL, error) {
		// tootctl made up a password and told nobody.
		if err := run(ctx, service, "bin/rails", "runner", `User.find_by!(email: "poster@`+host+`").update!(password: "`+e.secrets["password"]+`")`); err != nil {
			return nil, err
		}
		s, err := browse(ctx)
		if err != nil {
			return nil, err
		}
		s.do(authorize, nil)
		_, page := s.do("https://"+host+"/auth/sign_in", nil)
		form := hidden(page)
		form.Set("user[email]", "poster@"+host)
		form.Set("user[password]", e.secrets["password"])
		s.do("https://"+host+"/auth/sign_in", form)
		_, page = s.do(authorize, nil)
		l, _ := s.do("https://"+host+"/oauth/authorize", hidden(page))
		return l, s.err
	}
}

func approveAkkoma(ctx context.Context, authorize string) (*url.URL, error) {
	u, err := url.Parse(authorize)
	if err != nil {
		return nil, err
	}
	s, err := browse(ctx)
	if err != nil {
		return nil, err
	}
	_, page := s.do(authorize, nil)
	form, q := hidden(page), u.Query()
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "state"} {
		form.Set("authorization["+k+"]", q.Get(k))
	}
	form.Set("authorization[name]", "poster")
	form.Set("authorization[password]", e.secrets["password"])
	form.Set("authorization[scope][]", q.Get("scope"))
	l, _ := s.do("https://"+u.Host+"/oauth/authorize", form)
	return l, s.err
}

func approveGoToSocial(ctx context.Context, authorize string) (*url.URL, error) {
	s, err := browse(ctx)
	if err != nil {
		return nil, err
	}
	s.do(authorize, nil)
	s.do("https://gts.test/auth/sign_in", url.Values{"username": {"poster@gts.test"}, "password": {e.secrets["password"]}})
	s.do(authorize, nil)
	l, _ := s.do("https://gts.test/oauth/authorize", url.Values{})
	return l, s.err
}

func approveMy(ctx context.Context, authorize string) (*url.URL, error) {
	const host = "my.test"
	u, err := url.Parse(authorize)
	if err != nil {
		return nil, err
	}
	s, err := browse(ctx)
	if err != nil {
		return nil, err
	}
	signIn, _ := s.do(authorize, nil)
	if s.err != nil || signIn == nil {
		return nil, errors.Join(s.err, errors.New("my.test did not ask to sign in"))
	}
	_, page := s.do(signIn.String(), nil)
	csrf := func() string {
		if m := csrfToken.FindStringSubmatch(page); m != nil {
			return m[1]
		}
		s.err = errors.Join(s.err, errors.New("a screen of my.test has no csrf token"))
		return ""
	}
	s.do("https://"+host+"/auth/sign_in", url.Values{"csrf_token": {csrf()}, "email": {"poster@" + host}, "password": {e.secrets["password"]},
		"return_to": {signIn.Query().Get("return_to")}})
	var l *url.URL
	if l, page = s.do(authorize, nil); l != nil && s.err == nil { // the consent screen has its own address
		_, page = s.do(l.String(), nil)
	}
	consent := u.Query()
	consent.Set("csrf_token", csrf())
	consent.Set("decision", "approve")
	l, _ = s.do("https://"+host+"/oauth/authorize", consent)
	return l, s.err
}

// login gets a token of the server's administrator with the scope.
func login(ctx context.Context, server, scope string) (string, error) {
	host := e.servers[server].host
	var app oauthApp
	var err error
	ask, give := url.Values{}, url.Values{}
	if server == "my" { // a public client with PKCE (RFC 7591)
		err = api(ctx, e.client, "", http.MethodPost, "https://"+host+"/oauth/register", map[string]any{"client_name": "relay",
			"redirect_uris": []string{callback}, "token_endpoint_auth_method": "none", "scope": scope}, &app)
		verifier := rand.Text() + rand.Text()
		sum := sha256.Sum256([]byte(verifier))
		ask.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		ask.Set("code_challenge_method", "S256")
		give.Set("code_verifier", verifier)
	} else {
		app, err = register(ctx, host, scope)
	}
	if err != nil {
		return "", err
	}
	l, err := approvals[server](ctx, authorizeURL(host, scope, app, ask))
	if err != nil {
		return "", err
	}
	return exchange(ctx, host, app, l, give)
}

// TestLogin: an administrator's account tells the relay that it is one, with the narrowest scope (ADR-0009 §4).
func TestLogin(t *testing.T) {
	for _, l := range []struct{ server, scope string }{
		{"mastodon", "profile"}, {"open", "read:accounts"}, {"akkoma", "read:accounts"}, {"gotosocial", "read:accounts"}, {"my", "read:accounts"},
	} {
		t.Run(l.server, func(t *testing.T) {
			token, err := login(t.Context(), l.server, l.scope)
			if err != nil {
				t.Fatal(err)
			}
			var a struct {
				URL  string
				Role *struct {
					Name, Permissions string
				}
				Pleroma *struct {
					IsAdmin bool `json:"is_admin"`
				}
				Permissions []string
			}
			if err := api(t.Context(), e.client, token, http.MethodGet, "https://"+e.servers[l.server].host+"/api/v1/accounts/verify_credentials", nil, &a); err != nil {
				t.Fatal(err)
			}
			report.notef("login: %s with %q: %s", l.server, l.scope, mustJSON(a))
			admin := len(a.Permissions) > 0
			if a.Role != nil {
				admin = admin || a.Role.Permissions != "" && a.Role.Permissions != "0"
			}
			if a.Pleroma != nil {
				admin = admin || a.Pleroma.IsAdmin
			}
			if !admin {
				t.Errorf("%s does not tell that its administrator is one", l.server)
			}
		})
	}
	// Misskey has MiAuth. The screen at /miauth/{session} calls miauth/gen-token when the user approves.
	for user, want := range map[string]bool{"misskey_admin": true, "misskey": false} {
		t.Run(user, func(t *testing.T) {
			const base = "https://misskey.test/api/"
			session := rand.Text()
			if err := api(t.Context(), e.client, "", http.MethodPost, base+"miauth/gen-token",
				map[string]any{"i": e.tokens[user], "session": session, "name": "relay", "permission": []string{"read:account"}}, nil); err != nil {
				t.Fatal(err)
			}
			var c struct {
				OK    bool
				Token string
			}
			if err := api(t.Context(), e.client, "", http.MethodPost, base+"miauth/"+session+"/check", map[string]any{}, &c); err != nil || !c.OK {
				t.Fatalf("check: %t %v", c.OK, err)
			}
			var me struct {
				Username    string
				IsAdmin     *bool `json:"isAdmin"`
				IsModerator *bool `json:"isModerator"`
			}
			if err := api(t.Context(), e.client, "", http.MethodPost, base+"i", map[string]any{"i": c.Token}, &me); err != nil {
				t.Fatal(err)
			}
			report.notef("login: misskey with \"read:account\": %s", mustJSON(me))
			if me.IsAdmin == nil || *me.IsAdmin != want {
				t.Errorf("isAdmin of %s = %v", me.Username, me.IsAdmin)
			}
		})
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}
