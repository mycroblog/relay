//go:build interop

package interop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/app/admin/admintest"
)

const adminAPI = "https://" + liveHost + "/admin/api"

// adminCall makes a request to the admin API of live.test as its screen does, and returns the status with the body.
func adminCall(ctx context.Context, b *browser, method, path string, body any) (int, []byte, error) {
	in, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, adminAPI+path, bytes.NewReader(in))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://"+liveHost)
	res, err := b.c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	out, err := io.ReadAll(res.Body)
	return res.StatusCode, out, err
}

// liveSettings changes the settings of live.test through the admin API, as an operator's program does, and
// returns those before.
func liveSettings(ctx context.Context, t *testing.T, change func(s map[string]any)) map[string]any {
	t.Helper()
	token := liveToken(ctx, t)
	var before, after map[string]any
	if err := api(ctx, e.client, token, http.MethodGet, adminAPI+"/settings", nil, &before); err != nil {
		t.Fatal(err)
	}
	next := maps.Clone(before)
	change(next)
	if err := api(ctx, e.client, token, http.MethodPut, adminAPI+"/settings", next, &after); err != nil {
		t.Fatal(err)
	}
	return before
}

var enrollURL = regexp.MustCompile(`https://live\.test/admin/enroll#(relay_inv_\w+)`)

// liveToken is an API token of live.test. The first time, the test becomes an operator with the URL in the log of
// the container and a passkey of its own, and keeps the token it issues in .state.
func liveToken(ctx context.Context, t *testing.T) string {
	t.Helper()
	file := filepath.Join(".state", "live-token")
	if b, err := os.ReadFile(file); err == nil {
		token := strings.TrimSpace(string(b))
		if api(ctx, e.client, token, http.MethodGet, adminAPI+"/me", nil, nil) == nil {
			return token
		}
	}
	logs, err := exec.CommandContext(ctx, "docker", "logs", "relay-interop-live").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	m := enrollURL.FindSubmatch(logs)
	if m == nil {
		t.Fatal("no enrollment URL in the log of live.test")
	}
	b, err := newBrowser(e.client)
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string, body, v any) {
		t.Helper()
		status, out, err := adminCall(ctx, b, http.MethodPost, path, body)
		if err != nil || status != http.StatusOK {
			t.Fatalf("%s: %d %s %v (the enrollment ends an hour after ./stack.sh live)", path, status, out, err)
		}
		if err := json.Unmarshal(out, v); err != nil {
			t.Fatal(err)
		}
	}
	var options map[string]any
	post("/enroll/passkey/begin", map[string]string{"invitation": string(m[1]), "name": "interop"}, &options)
	var me struct{ Kind string }
	post("/enroll/passkey/finish", json.RawMessage((&admintest.Authenticator{Origin: "https://" + liveHost}).Create(t, options)), &me)
	var issued struct{ Token string }
	post("/tokens", map[string]any{"name": "interop", "write": true}, &issued)
	if err := os.WriteFile(file, []byte(issued.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	return issued.Token
}

// loginToLive logs in to the relay as the administrator of host, with walk for the screens of their server. It
// returns where the relay sends the browser in the end.
func loginToLive(ctx context.Context, b *browser, host string, walk approve) (*url.URL, error) {
	status, out, err := adminCall(ctx, b, http.MethodPost, "/server/login", map[string]string{"host": host, "by": "account"})
	if err != nil || status != http.StatusOK {
		return nil, errors.Join(err, fmt.Errorf("the login began with %d %s", status, out))
	}
	var l struct{ Redirect string }
	if err := json.Unmarshal(out, &l); err != nil {
		return nil, err
	}
	back, err := walk(ctx, l.Redirect)
	if err != nil {
		return nil, err
	}
	if back == nil || !strings.HasPrefix(back.String(), adminAPI+"/server/login/callback?") {
		return nil, fmt.Errorf("the server sent the browser to %v", back)
	}
	to, _, err := b.do(ctx, back.String(), nil)
	return to, err
}

// miAuth approves as the user of the token, as the screen at /miauth/{session} does.
func miAuth(token string) approve {
	return func(ctx context.Context, authorize string) (*url.URL, error) {
		u, err := url.Parse(authorize)
		if err != nil {
			return nil, err
		}
		session, q := strings.TrimPrefix(u.Path, "/miauth/"), u.Query()
		if err := api(ctx, e.client, "", http.MethodPost, "https://"+u.Host+"/api/miauth/gen-token", map[string]any{"i": token, "session": session,
			"name": q.Get("name"), "permission": strings.Split(q.Get("permission"), ",")}, nil); err != nil {
			return nil, err
		}
		return url.Parse(q.Get("callback") + "?" + url.Values{"session": {session}}.Encode())
	}
}

// TestLiveAdmin: the administrator of every participant logs in to the relay with their account, sees their own
// server and no other, and a user who is no administrator is refused (ADR-0009 §4, FR-404, FR-405).
func TestLiveAdmin(t *testing.T) {
	ctx := t.Context()
	if res, err := e.client.Get("https://" + liveHost + "/actor"); err != nil || res.StatusCode != http.StatusOK {
		t.Skipf("live.test is not running (./stack.sh live): %v", err)
	} else {
		_ = res.Body.Close()
	}
	walks := map[string]approve{"misskey": miAuth(e.tokens["misskey_admin"])}
	for n, f := range approvals {
		walks[n] = f
	}
	for _, n := range names() {
		t.Run(n, func(t *testing.T) {
			b, err := newBrowser(e.client)
			if err != nil {
				t.Fatal(err)
			}
			host := e.servers[n].host
			to, err := loginToLive(ctx, b, host, walks[n])
			if err != nil || to == nil || to.Path != "/admin/server" {
				t.Fatalf("ended at %v: %v", to, err)
			}
			status, out, err := adminCall(ctx, b, http.MethodGet, "/me", nil)
			var me struct{ Kind, Host, Name string }
			if err != nil || status != http.StatusOK || json.Unmarshal(out, &me) != nil || me.Kind != "admin" || me.Host != host {
				t.Fatalf("who: %d %s %v", status, out, err)
			}
			report.notef("admin login: %s as %s", host, me.Name)
			if status, out, err := adminCall(ctx, b, http.MethodGet, "/participants/"+host, nil); err != nil || status != http.StatusOK {
				t.Errorf("its own server: %d %s %v", status, out, err)
			}
			other := "open.test"
			if host == other {
				other = "my.test"
			}
			if status, out, err := adminCall(ctx, b, http.MethodGet, "/participants/"+other, nil); err != nil || status != http.StatusForbidden {
				t.Errorf("another server: %d %s %v", status, out, err)
			}
		})
	}
	t.Run("no administrator", func(t *testing.T) {
		b, err := newBrowser(e.client)
		if err != nil {
			t.Fatal(err)
		}
		to, err := loginToLive(ctx, b, "misskey.test", miAuth(e.tokens["misskey"]))
		if err != nil || to == nil || to.Query().Get("error") != "not_administrator" {
			t.Fatalf("ended at %v: %v", to, err)
		}
	})
	// Misskey's tokens are gone after each login.
	left, err := sql(ctx, "misskey", `SELECT count(*) FROM access_token WHERE name = '`+liveHost+`'`)
	if err != nil || strings.TrimSpace(left) != "0" {
		t.Errorf("tokens left at misskey.test: %q %v", left, err)
	}
}
