// SPDX-License-Identifier: AGPL-3.0-only

package adminapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	appadmin "github.com/mycroblog/relay/internal/app/admin"
	"github.com/mycroblog/relay/internal/app/admin/admintest"
	"github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/participation"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	domain "github.com/mycroblog/relay/internal/domain/participation"
	"github.com/mycroblog/relay/internal/domain/signature"
	"github.com/mycroblog/relay/internal/interface/adminapi"
	"github.com/mycroblog/relay/internal/interface/admincli"
)

const origin = "https://relay.example"

// relay is the admin API on a database, with a pending server at masto.example and an accepted one at my.example.
type relay struct {
	mux   *http.ServeMux
	admin *appadmin.Service
	txt   map[string][]string
}

func newRelay(t *testing.T) *relay {
	t.Helper()
	ctx := t.Context()
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(ctx, dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := signature.NewRelayKeys(origin+"/actor", []*rsa.PrivateKey{key})
	if err != nil {
		t.Fatal(err)
	}
	people := d.Participation()
	for host, approval := range map[string]domain.Approval{"masto.example": domain.Pending, "my.example": domain.Accepted} {
		if _, err := people.Update(ctx, host, 0, func(*domain.Participant) (domain.Participant, []domain.Response, error) {
			p := domain.Participant{Host: host, Actor: "https://" + host + "/actor", Inbox: "https://" + host + "/inbox", Method: domain.Mastodon,
				FollowID: "https://" + host + "/f/1", Follow: json.RawMessage(`{"type":"Follow"}`), Approval: approval, Version: 1}
			if approval == domain.Accepted {
				p.Delivery, p.AcceptDelivered = domain.Delivering, true
			}
			return p, nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	r := &relay{mux: http.NewServeMux(), txt: map[string][]string{}}
	r.admin = &appadmin.Service{Store: d.Admin(), Host: "relay.example", Origin: origin, Client: &admintest.Servers{},
		LookupTXT: func(_ context.Context, name string) ([]string, error) { return r.txt[name], nil },
		Participant: func(ctx context.Context, host string) (domain.Approval, bool, error) {
			p, found, err := people.Participant(ctx, host)
			return p.Approval, found, err
		}}
	if err := r.admin.Init(); err != nil {
		t.Fatal(err)
	}
	api := &adminapi.API{
		Admin: r.admin, Origin: origin, Screen: "/admin", Logger: dbtest.Logger(t),
		Participation: &participation.Service{Store: people, Wake: func() {}, Changed: func() {},
			Relay: domain.Relay{Actor: origin + "/actor", NewID: func() string { return origin + "/activities/" + rand.Text() }}},
		Intake:   &intake.Service{Store: d.Intake()},
		Delivery: &delivery.Admin{Store: d.Delivery(), Log: d.Log()},
		Rotation: &appsig.Rotation{Store: d.Rotation(), Keys: func() signature.RelayKeys { return keys }, Host: "relay.example", Logger: dbtest.Logger(t)},
		Sources: []appadmin.Source{
			{Module: appadmin.Module, List: d.Admin().Changes}, {Module: participation.Module, List: people.Changes},
			{Module: intake.Module, List: d.Intake().Changes}, {Module: delivery.Module, List: d.Delivery().Changes},
			{Module: appsig.Module, List: d.Rotation().Changes},
		},
	}
	api.Register(r.mux)
	return r
}

// browser is a client that keeps cookies, as a page of the relay's origin.
type browser struct {
	t      *testing.T
	base   string
	client *http.Client
	origin string
}

func (r *relay) browser(t *testing.T) *browser {
	t.Helper()
	s := httptest.NewTLSServer(r.mux)
	t.Cleanup(s.Close)
	c := s.Client()
	c.Jar, _ = cookiejar.New(nil)
	return &browser{t: t, base: s.URL, client: c, origin: origin}
}

// do makes a request and wants the status; it reads the answer into v.
func (b *browser) do(method, path string, body any, want int, v any) {
	b.t.Helper()
	var rd io.Reader
	if raw, ok := body.([]byte); ok {
		rd = bytes.NewReader(raw)
	} else if body != nil {
		j, err := json.Marshal(body)
		if err != nil {
			b.t.Fatal(err)
		}
		rd = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(b.t.Context(), method, b.base+adminapi.BaseURL+path, rd)
	if err != nil {
		b.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.origin != "" {
		req.Header.Set("Origin", b.origin)
	}
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	if res.StatusCode != want {
		b.t.Fatalf("%s %s: %d, want %d: %s", method, path, res.StatusCode, want, got)
	}
	if v != nil {
		if err := json.Unmarshal(got, v); err != nil {
			b.t.Fatalf("%s %s: %v: %s", method, path, err, got)
		}
	}
}

// enroll makes the browser's user the first operator.
func (b *browser) enroll(r *relay, auth *admintest.Authenticator) {
	b.t.Helper()
	u, err := r.admin.Enrollment(b.t.Context())
	if err != nil {
		b.t.Fatal(err)
	}
	_, secret, _ := strings.Cut(u, "#")
	var opts map[string]any
	b.do("POST", "/enroll/passkey/begin", map[string]string{"invitation": secret, "name": "Alice", "passkey_name": "key"}, 200, &opts)
	var me adminapi.Me
	b.do("POST", "/enroll/passkey/finish", auth.Create(b.t, opts), 200, &me)
	if me.Kind != "operator" || me.Name != "Alice" || !me.Write {
		b.t.Fatalf("enrolled: %+v", me)
	}
}

func TestOperator(t *testing.T) {
	r := newRelay(t)
	b := r.browser(t)
	auth := &admintest.Authenticator{Origin: origin}
	b.do("GET", "/me", nil, 401, nil)
	b.enroll(r, auth)

	t.Run("a login", func(t *testing.T) {
		b := r.browser(t)
		var opts map[string]any
		b.do("POST", "/login/passkey/begin", nil, 200, &opts)
		b.do("POST", "/login/passkey/finish", auth.GetAny(t, opts), 200, nil)
		b.do("GET", "/me", nil, 200, nil)
		b.do("POST", "/logout", nil, 204, nil)
		b.do("GET", "/me", nil, 401, nil)
	})
	t.Run("a change from elsewhere", func(t *testing.T) {
		for _, o := range []string{"https://evil.example", "null", ""} {
			other := *b
			other.t, other.origin = t, o
			other.do("POST", "/participants/masto.example/approve", nil, 403, nil)
		}
	})
	t.Run("settings", func(t *testing.T) {
		var s, got adminapi.Settings
		b.do("GET", "/settings", nil, 200, &s)
		s.JoinMode, s.DisplayName, s.RetentionSeconds, s.Width = "open", "Relay", 3600, 2
		s.Condition.ExcludeTags = &[]string{"#NSFW"}
		b.do("PUT", "/settings", s, 200, &got)
		if got.JoinMode != "open" || got.DisplayName != "Relay" || got.RetentionSeconds != 3600 || got.Width != 2 || !slices.Equal(*got.Condition.ExcludeTags, []string{"nsfw"}) {
			t.Fatalf("%+v", got)
		}
		s.RetentionSeconds = 1
		b.do("PUT", "/settings", s, 400, nil)
		s.RetentionSeconds, s.JoinMode = 3600, "anything"
		b.do("PUT", "/settings", s, 400, nil)
	})
	t.Run("participants", func(t *testing.T) {
		var ps []adminapi.Participant
		b.do("GET", "/participants?approval=pending", nil, 200, &ps)
		if len(ps) != 1 || ps[0].Host != "masto.example" {
			t.Fatalf("%+v", ps)
		}
		var p adminapi.Participant
		b.do("POST", "/participants/Masto.example/approve", nil, 200, &p)
		if p.Approval != "accepted" || p.Delivery != "awaiting-accept" {
			t.Fatalf("%+v", p)
		}
		b.do("POST", "/participants/my.example/pause", nil, 200, &p)
		if p.Delivery != "paused-operator" {
			t.Fatalf("%+v", p)
		}
		b.do("POST", "/participants/my.example/resume", nil, 200, nil)
		b.do("POST", "/participants/nobody.example/approve", nil, 404, nil)
		var d adminapi.ParticipantDetail
		b.do("GET", "/participants/my.example", nil, 200, &d)
		if d.Host != "my.example" || d.Status.Behind != 0 || d.Status.Health != nil || len(d.Status.GivenUp.Recent) != 0 {
			t.Fatalf("%+v", d)
		}
	})
	t.Run("blocks", func(t *testing.T) {
		b.do("PUT", "/blocks/bad.example", map[string]string{"reason": "spam"}, 204, nil)
		var bs []adminapi.Block
		b.do("GET", "/blocks", nil, 200, &bs)
		if len(bs) != 1 || bs[0].Domain != "bad.example" || bs[0].Reason != "spam" {
			t.Fatalf("%+v", bs)
		}
		b.do("DELETE", "/blocks/bad.example", nil, 204, nil)
		b.do("DELETE", "/blocks/bad.example", nil, 404, nil)
	})
	t.Run("the last operator", func(t *testing.T) {
		var os []adminapi.Operator
		b.do("GET", "/operators", nil, 200, &os)
		b.do("DELETE", "/operators/"+os[0].Id, nil, 409, nil)
	})
	t.Run("changes", func(t *testing.T) {
		var actions []string
		for path := "/changes?limit=2"; ; {
			var p adminapi.ChangePage
			b.do("GET", path, nil, 200, &p)
			for _, c := range p.Changes {
				if c.Action != "invitation.enroll" && c.Who.Kind != "operator" {
					t.Errorf("who: %+v", c)
				}
				actions = append(actions, c.Action)
			}
			if p.Next == nil {
				break
			}
			path = "/changes?limit=2&cursor=" + *p.Next
		}
		for _, want := range []string{"invitation.enroll", "settings.put", "width.set", "participant.approve", "participant.pause",
			"participant.resume", "block.add", "block.remove"} {
			if !slices.Contains(actions, want) {
				t.Errorf("no %s in %v", want, actions)
			}
		}
		b.do("GET", "/changes?cursor=%21", nil, 400, nil)
	})
}

// TestParticipantAdministrator: a participant's administrator sees and changes their own server only (FR-405).
func TestParticipantAdministrator(t *testing.T) {
	r := newRelay(t)
	b := r.browser(t)
	var l adminapi.ServerLogin
	b.do("POST", "/server/login", map[string]string{"host": "nobody.example", "by": "domain"}, 403, nil)
	b.do("POST", "/server/login", map[string]string{"host": "my.example", "by": "domain"}, 200, &l)
	b.do("POST", "/server/login/domain", map[string]string{"host": "my.example"}, 409, nil)
	r.txt[*l.Name] = []string{*l.Value}
	var me adminapi.Me
	b.do("POST", "/server/login/domain", map[string]string{"host": "my.example"}, 200, &me)
	if me.Kind != "admin" || me.Host == nil || *me.Host != "my.example" {
		t.Fatalf("%+v", me)
	}
	var d adminapi.ParticipantDetail
	b.do("GET", "/participants/my.example", nil, 200, &d)
	var p adminapi.Participant
	b.do("PUT", "/participants/my.example/condition", map[string]any{"include_langs": []string{"ja"}}, 200, &p)
	if !slices.Equal(*p.Condition.IncludeLangs, []string{"ja"}) {
		t.Fatalf("%+v", p.Condition)
	}
	b.do("PUT", "/participants/masto.example/condition", map[string]any{}, 403, nil)
	for _, path := range []string{"/participants/masto.example", "/participants", "/settings", "/keys", "/blocks", "/changes", "/operators", "/tokens",
		"/passkeys", "/identities"} {
		b.do("GET", path, nil, 403, nil)
	}
	for _, path := range []string{"/participants/my.example/approve", "/participants/my.example/pause", "/keys/end-rotation"} {
		b.do("POST", path, nil, 403, nil)
	}
	b.do("PUT", "/blocks/masto.example", map[string]string{}, 403, nil)
	b.do("DELETE", "/blocks/masto.example", nil, 403, nil)
	b.do("PUT", "/settings", adminapi.Settings{}, 403, nil)
}

func TestCommandLine(t *testing.T) {
	r := newRelay(t)
	b := r.browser(t)
	b.enroll(r, &admintest.Authenticator{Origin: origin})
	issue := func(write bool) string {
		var v adminapi.IssuedToken
		b.do("POST", "/tokens", map[string]any{"name": "cli", "write": write}, 200, &v)
		return v.Token
	}
	s := httptest.NewServer(r.mux)
	defer s.Close()
	run := func(token string, args ...string) (string, error) {
		var out bytes.Buffer
		err := admincli.Run(t.Context(), args, []string{admincli.URLVariable + "=" + s.URL, admincli.TokenVariable + "=" + token}, &out)
		return out.String(), err
	}
	write, read := issue(true), issue(false)
	for _, c := range []struct {
		args []string
		want string // a pattern of the output
	}{
		{[]string{"me"}, `token\s+cli\s+read and write`},
		{[]string{"settings", "set", "-join-mode", "open", "-retention", "48h", "-exclude-tags", "nsfw,ads"}, `(?s)join-mode\s+open.*retention\s+48h.*exclude-tags\s+\S*nsfw`},
		{[]string{"settings"}, `retention\s+48h`},
		{[]string{"participants", "-approval", "pending"}, `masto\.example\s+pending`},
		{[]string{"approve", "masto.example"}, `masto\.example\s+accepted\s+awaiting-accept`},
		{[]string{"participant", "my.example"}, `(?s)approval\s+accepted.*behind\s+0`},
		{[]string{"condition", "my.example", "-include-tags", "go", "-reject-unlabeled"}, `(?s)include-tags\s+go.*reject-unlabeled\s+true`},
		{[]string{"block", "bad.example", "sends", "spam"}, `^$`},
		{[]string{"blocks"}, `bad\.example .*sends spam`},
		{[]string{"unblock", "bad.example"}, `^$`},
		{[]string{"keys"}, `current\s+https://relay\.example/actor#`},
		{[]string{"keys", "end-rotation"}, `previous\s+-`},
		{[]string{"operators"}, `Alice`},
		{[]string{"changes", "-target", "bad.example"}, `token:cli\s+block\.remove\s+bad\.example`},
		{[]string{"-json", "blocks"}, `^\[\]\n$`},
	} {
		out, err := run(write, c.args...)
		if err != nil || !regexp.MustCompile(c.want).MatchString(out) {
			t.Errorf("%v: %v\n%s", c.args, err, out)
		}
	}
	if _, err := run(read, "settings"); err != nil {
		t.Error(err)
	}
	if _, err := run(read, "pause", "my.example"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("a change with a token that reads: %v", err)
	}
	if _, err := run("relay_tok_nothing", "me"); err == nil || !strings.Contains(err.Error(), "unauthenticated") {
		t.Errorf("an unknown token: %v", err)
	}
	if err := admincli.Run(t.Context(), []string{"me"}, []string{admincli.URLVariable + "=http://relay.example", admincli.TokenVariable + "=x"}, io.Discard); err == nil {
		t.Error("the token went without TLS")
	}
}

// TestPublicMatchesSpec: the operations that need no login are those that the specification marks.
func TestPublicMatchesSpec(t *testing.T) {
	spec, err := os.ReadFile("../../../api/admin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var path, method string
	var open []string
	r := newRelay(t)
	s := httptest.NewServer(r.mux)
	defer s.Close()
	for line := range strings.Lines(string(spec)) {
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "  /"):
			path = strings.TrimSuffix(strings.TrimSpace(line), ":")
		case slices.Contains([]string{"    get:", "    post:", "    put:", "    delete:"}, line):
			method = strings.ToUpper(strings.Trim(line, " :"))
			// Every operation is first taken as closed; those marked open are taken out below.
			open = append(open, method+" "+path)
		case line == "      security: []":
			open[len(open)-1] = "open " + open[len(open)-1]
		case strings.HasPrefix(line, "components:"):
			path = ""
		}
	}
	for _, o := range open {
		op, isOpen := strings.CutPrefix(o, "open ")
		method, path, _ := strings.Cut(op, " ")
		path = strings.NewReplacer("{id}", "x", "{host}", "my.example", "{domain}", "bad.example").Replace(path)
		req, err := http.NewRequestWithContext(t.Context(), method, s.URL+adminapi.BaseURL+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", origin)
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var e adminapi.Error
		_ = json.NewDecoder(res.Body).Decode(&e)
		_ = res.Body.Close()
		if closed := e.Error == "unauthenticated"; closed == isOpen {
			t.Errorf("%s: open in the specification %v, answered %d %s", op, isOpen, res.StatusCode, e.Error)
		}
	}
	if n := strings.Count(string(spec), "operationId:"); len(open) != n {
		t.Fatalf("read %d of %d operations", len(open), n)
	}
}
