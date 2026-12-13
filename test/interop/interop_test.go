//go:build interop

// Package interop checks, against real servers, what project/adr takes for granted about them (ADR-0010 §4).
// README.md tells how to run it.
package interop

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/test/interop/probe"
)

const (
	relayHost   = "relay.test"   // most tests
	rotateHost  = "rotate.test"  // its key changes the way ADR-0005 decides
	samekeyHost = "samekey.test" // its key changes under the same ID

	// arrives is how long something that should happen may take, and quiet how long something that should not
	// is watched for.
	arrives = 60 * time.Second
	quiet   = 12 * time.Second
)

type env struct {
	relays  map[string]*probe.Relay
	relay   *probe.Relay // relays[relayHost]
	client  *http.Client
	servers map[string]*server
	secrets map[string]string
	tokens  map[string]string
}

var e env

func TestMain(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	err := setup(ctx)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "interop:", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := report.write(".state/results.md"); err != nil {
		fmt.Fprintln(os.Stderr, "interop:", err)
		code = 1
	}
	os.Exit(code)
}

func setup(ctx context.Context) error {
	raw, err := os.ReadFile(".state/env.json")
	if err != nil {
		return fmt.Errorf("the stack is not up (./stack.sh up): %w", err)
	}
	if err := json.Unmarshal(raw, &e.secrets); err != nil {
		return err
	}
	ca, err := os.ReadFile(".state/certs/ca.pem")
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	// Every name of the stack is the proxy.
	e.client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "127.0.0.1:18643")
		},
	}}
	e.relays = map[string]*probe.Relay{}
	for _, host := range []string{relayHost, rotateHost, samekeyHost} {
		k, err := probe.NewKey("https://" + host + "/actor#main-key")
		if err != nil {
			return err
		}
		e.relays[host] = probe.New(host, e.client, k)
	}
	e.relay = e.relays[relayHost]
	if dir := os.Getenv("INTEROP_CAPTURE"); dir != "" {
		for _, r := range e.relays {
			r.Capture(dir)
		}
	}
	addr := os.Getenv("INTEROP_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:18680"
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	go func() {
		_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if relay := e.relays[r.Host]; relay != nil {
				relay.ServeHTTP(w, r)
				return
			}
			w.WriteHeader(http.StatusMisdirectedRequest)
		}))
	}()
	e.tokens = maps.Clone(e.secrets)
	if e.tokens["gts"], err = signInGoToSocial(ctx, e.client, e.secrets["password"], "read write admin"); err != nil {
		return fmt.Errorf("signing in to gts.test: %w", err)
	}
	if e.tokens["my"], err = signInMy(ctx, e.client, e.secrets["password"]); err != nil {
		return fmt.Errorf("signing in to my.test: %w", err)
	}
	e.servers = map[string]*server{
		"mastodon":   mastodon("mastodon", "mastodon.test", "mastodon", e.tokens["mastodon"], e.client),
		"open":       mastodon("open", "open.test", "mastodon_open", e.tokens["open"], e.client),
		"misskey":    misskey(e.tokens["misskey_admin"], e.tokens["misskey"], e.client),
		"gotosocial": gotosocial(e.tokens["gts"], e.client),
		"akkoma":     akkoma(e.tokens["akkoma"], e.client),
		"my":         my(e.tokens["my"], e.client),
	}
	for _, r := range e.relays {
		if err := joinAll(ctx, r); err != nil {
			return fmt.Errorf("%s: %w", r.Host, err)
		}
	}
	return nil
}

func statePath(r *probe.Relay) string { return filepath.Join(".state", r.Host+".json") }

// joinAll makes every server join the relay that has not in an earlier run. What joined is saved even when
// something fails, because a server sends its Follow only once.
func joinAll(ctx context.Context, r *probe.Relay) (err error) {
	if err := r.Load(statePath(r)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	defer func() { err = errors.Join(err, r.Save(statePath(r))) }()
	for _, name := range names() {
		s := e.servers[name]
		if p := r.Participant(s.host); p != nil {
			continue
		}
		if err := s.join(ctx, r.Host); err != nil {
			return fmt.Errorf("%s: joining: %w", name, err)
		}
		wait, cancel := context.WithTimeout(ctx, arrives)
		err := poll(wait, func() (bool, error) {
			p := r.Participant(s.host)
			// GoToSocial drops a Follow of its instance actor: its users push to the relay instead.
			return p != nil && (!p.LitePub || name == "gotosocial" || p.FollowBack == "accepted"), nil
		})
		cancel()
		if err != nil {
			p := r.Participant(s.host)
			r.Forget(s.host)
			return fmt.Errorf("%s did not join, or did not accept the relay's own Follow: %w; %+v", name, err, p)
		}
	}
	return nil
}

// poll calls check until it is true or ctx ends.
func poll(ctx context.Context, check func() (bool, error)) error {
	for {
		ok, err := check()
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("%w; last: %w", ctx.Err(), err)
			}
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// names are the servers' names in a fixed order.
func names() []string { return slices.Sorted(maps.Keys(e.servers)) }

func unique(what string) string { return "interop " + what + " " + strings.ToLower(rand.Text()[:10]) }

// sent waits for an activity that relay.test accepted from the server. It returns nil when none comes.
func sent(t *testing.T, from string, within time.Duration, match func(*probe.Received) bool) *probe.Received {
	t.Helper()
	return sentTo(t, e.relay, from, within, match)
}

func sentTo(t *testing.T, relay *probe.Relay, from string, within time.Duration, match func(*probe.Received) bool) *probe.Received {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	host := e.servers[from].host
	r, err := relay.WaitReceived(ctx, func(r *probe.Received) bool { return r.Host() == host && r.Status/100 == 2 && match(r) })
	if err != nil {
		return nil
	}
	return r
}

// of matches an activity of the type about the object.
func of(typ, object string) func(*probe.Received) bool {
	return func(r *probe.Received) bool { return r.Type == typ && r.Object == object }
}

// with matches an activity of the type whose body has the part.
func with(typ, part string) func(*probe.Received) bool {
	return func(r *probe.Received) bool { return r.Type == typ && strings.Contains(string(r.Body), part) }
}

// deliverAll sends an activity to every server but the sender.
func deliverAll(t *testing.T, from string, activity any) {
	t.Helper()
	for _, to := range others(from) {
		deliver(t, e.relay, to, activity)
	}
}

func deliver(t *testing.T, relay *probe.Relay, to string, activity any) {
	t.Helper()
	d, err := relay.Deliver(t.Context(), relay.Participant(e.servers[to].host).Inbox, activity)
	if err != nil {
		t.Errorf("%s: %v", to, err)
		return
	}
	t.Logf("%s answered %d %.160s", to, d.Status, strings.TrimSpace(d.Body))
}

// others are the servers without the sender.
func others(from string) []string {
	return slices.DeleteFunc(names(), func(n string) bool { return n == from })
}

// publish posts on a server and waits for what it sends the relay: a Create, or Akkoma's relay Announce.
func publish(t *testing.T, from string) (post, string, *probe.Received) {
	t.Helper()
	p, text, r := publishMaybe(t, from, "public")
	if r == nil {
		t.Fatalf("%s did not send %s", from, p.uri)
	}
	return p, text, r
}

// publishMaybe is publish for a post that the server may keep from the relay. Then the Received is nil.
func publishMaybe(t *testing.T, from, visibility string) (post, string, *probe.Received) {
	t.Helper()
	text := unique("post")
	p, err := e.servers[from].post(t.Context(), text, visibility)
	if err != nil {
		t.Fatalf("%s: posting: %v", from, err)
	}
	within := arrives
	if visibility != "public" {
		within = quiet
	}
	r := sent(t, from, within, func(r *probe.Received) bool { return (r.Type == "Create" || r.Type == "Announce") && r.Object == p.uri })
	return p, text, r
}

// spread makes every other server take a post, and checks that it did.
func spread(t *testing.T, from string, p post) {
	t.Helper()
	deliverAll(t, from, e.relay.Announce(p.uri))
	for _, to := range others(from) {
		if !fetches(from, to) {
			continue
		}
		ctx, cancel := context.WithTimeout(t.Context(), arrives)
		err := poll(ctx, func() (bool, error) { return yes(has, p.uri)(ctx, e.servers[to]) })
		cancel()
		if err != nil {
			t.Fatalf("%s did not take %s by Announce: %v", to, p.uri, err)
		}
	}
}

// signed tells whether an activity has an author's linked data signature, which must then be valid.
func signed(t *testing.T, r *probe.Received) bool {
	t.Helper()
	if probe.ParseLDSignature(r.Body) == nil {
		return false
	}
	owner, err := e.relay.VerifyLD(t.Context(), r.Body)
	if err != nil || owner != r.Actor {
		t.Errorf("the linked data signature of %s by %s: owner %s, %v", r.ID, r.Actor, owner, err)
	}
	return true
}

// expectation is what a test expects of each receiver.
type expectation map[string]bool

// observe polls every receiver until check is true, or until it has been false for as long as it should be,
// and compares the outcome with want. It records the outcome in the report.
func observe(t *testing.T, scenario, from string, want expectation, check func(ctx context.Context, s *server) (bool, error)) {
	t.Helper()
	var wg sync.WaitGroup
	for to, expected := range want {
		wg.Go(func() {
			limit := arrives
			if !expected {
				limit = quiet
			}
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			var last error
			got := poll(ctx, func() (bool, error) {
				ok, err := check(context.WithoutCancel(ctx), e.servers[to])
				last = err
				return ok, err
			}) == nil
			report.add(scenario, from, to, got, expected)
			if last != nil {
				t.Errorf("%s: %s → %s: %v", scenario, from, to, last)
			} else if got != expected {
				t.Errorf("%s: %s → %s = %t, want %t", scenario, from, to, got, expected)
			}
		})
	}
	wg.Wait()
}

// yes reads a count.
func yes(query func(*server) string, uri string) func(context.Context, *server) (bool, error) {
	return func(ctx context.Context, s *server) (bool, error) {
		v, err := s.read(ctx, query(s), uri)
		return v != "0" && v != "", err
	}
}

func not(check func(context.Context, *server) (bool, error)) func(context.Context, *server) (bool, error) {
	return func(ctx context.Context, s *server) (bool, error) {
		ok, err := check(ctx, s)
		return !ok && err == nil, err
	}
}

func contains(query func(*server) string, uri, part string) func(context.Context, *server) (bool, error) {
	return func(ctx context.Context, s *server) (bool, error) {
		v, err := s.read(ctx, query(s), uri)
		return strings.Contains(v, part), err
	}
}

func has(s *server) string  { return s.has }
func text(s *server) string { return s.text }
func name(s *server) string { return s.name }

// expect makes an expectation of every server but the sender.
func expect(from string, f func(to string) bool) expectation {
	want := expectation{}
	for _, to := range others(from) {
		want[to] = f(to)
	}
	return want
}

// --- report ---

type outcome struct {
	scenario, from, to string
	got, want          bool
}

type results struct {
	mu   sync.Mutex
	rows []outcome
	note []string
}

var report results

func (r *results) add(scenario, from, to string, got, want bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, outcome{scenario, from, to, got, want})
}

func (r *results) notef(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.note = append(r.note, fmt.Sprintf(format, args...))
}

// write makes a table per scenario, senders down and receivers across: ○ and × as observed, ! where it is not
// what the test expects.
func (r *results) write(path string) error {
	var b strings.Builder
	var scenarios []string
	for _, o := range r.rows {
		if !slices.Contains(scenarios, o.scenario) {
			scenarios = append(scenarios, o.scenario)
		}
	}
	for _, sc := range scenarios {
		fmt.Fprintf(&b, "## %s\n\n| from | %s |\n| --- |%s\n", sc, strings.Join(names(), " | "), strings.Repeat(" --- |", len(e.servers)))
		var froms []string
		cells := map[string]string{}
		for _, o := range r.rows {
			if o.scenario != sc {
				continue
			}
			if !slices.Contains(froms, o.from) {
				froms = append(froms, o.from)
			}
			mark := map[bool]string{true: "○", false: "×"}[o.got]
			if o.got != o.want {
				mark += " !"
			}
			cells[o.from+"→"+o.to] = mark
		}
		slices.Sort(froms)
		for _, f := range froms {
			fmt.Fprintf(&b, "| %s |", f)
			for _, to := range names() {
				fmt.Fprintf(&b, " %s |", cells[f+"→"+to])
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if len(r.note) > 0 {
		slices.Sort(r.note)
		b.WriteString("## Notes\n\n- " + strings.Join(r.note, "\n- ") + "\n")
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}
