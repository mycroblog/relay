// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	outboundadapter "github.com/mycroblog/relay/internal/adapter/outbound"
	"github.com/mycroblog/relay/internal/app/recordlog"
	intakedomain "github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
	domain "github.com/mycroblog/relay/internal/domain/participation"
	"github.com/mycroblog/relay/internal/interface/push"
	"github.com/mycroblog/relay/internal/platform/config"
)

var relayKey = sync.OnceValue(func() string {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
})

// receiver is the inbox of a participant.
type receiver struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []string // the posts announced, in order
	// holds is closed once it may answer; nil: at once.
	holds chan struct{}
	// idle tells that nothing may come now; stray counts what came all the same.
	idle  bool
	stray int
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		var a struct {
			Object json.RawMessage `json:"object"`
		}
		_ = json.Unmarshal(b, &a)
		r.mu.Lock()
		r.got = append(r.got, strings.Trim(string(a.Object), `"`))
		holds := r.holds
		if r.idle {
			r.stray++
		}
		r.mu.Unlock()
		if holds != nil {
			<-holds
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(r.srv.Close)
	// The relay reaches it as 127.0.0.1 on port 443.
	roots := x509.NewCertPool()
	roots.AddCert(r.srv.Certificate())
	_, port, err := net.SplitHostPort(r.srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	outboundForTests = func(o *outboundadapter.Options) { o.DialPort, o.RootCAs = port, roots }
	t.Cleanup(func() { outboundForTests = nil })
	return r
}

// expect tells whether posts may come from now on.
func (r *receiver) expect(posts bool) { r.mu.Lock(); defer r.mu.Unlock(); r.idle = !posts }

func (r *receiver) posts() []string { r.mu.Lock(); defer r.mu.Unlock(); return slices.Clone(r.got) }

// relay is a relay in a database of its own, with a participant whose inbox is the receiver's.
type testRelay struct {
	t    *testing.T
	env  []string
	recv *receiver
	log  *slog.Logger
	next int
}

func newTestRelay(t *testing.T, env ...string) *testRelay {
	t.Helper()
	r := &testRelay{t: t, recv: newReceiver(t), log: slog.New(slog.DiscardHandler)}
	if testing.Verbose() {
		r.log = dbtest.Logger(t)
	}
	r.env = append([]string{"RELAY_HOST=relay.example", "RELAY_DATABASE=postgres", "RELAY_DATABASE_URL=" + dbtest.PostgresURL(t),
		"RELAY_KEY_SOURCE=env", "RELAY_KEY_PEM=" + relayKey(), "RELAY_LISTEN=127.0.0.1:0", "RELAY_SHUTDOWN_TIMEOUT=2m",
		"RELAY_ALLOW_PRIVATE_NETWORKS=true", "RELAY_BROKER_NAME=" + brokertest.Name()}, env...)
	db, err := OpenDatabase(t.Context(), r.config())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.ApplySchema(t.Context(), r.log, false); err != nil {
		t.Fatal(err)
	}
	s, err := storesOf(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.participation.Update(t.Context(), "b.example", 0, func(*domain.Participant) (domain.Participant, []domain.Response, error) {
		return domain.Participant{Host: "b.example", Actor: "https://b.example/actor", Inbox: "https://127.0.0.1/inbox", Method: domain.Mastodon,
			FollowID: "https://b.example/follow", Follow: json.RawMessage("{}"), Approval: domain.Accepted, Delivery: domain.Delivering, AcceptDelivered: true, Version: 1}, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *testRelay) config(env ...string) *config.Config {
	r.t.Helper()
	cfg, err := config.Load(append(slices.Clone(r.env), env...))
	if err != nil {
		r.t.Fatal(err)
	}
	return cfg
}

// process puts a process together, without running it.
func (r *testRelay) process(env ...string) (*modules, *parts) {
	r.t.Helper()
	cfg := r.config(env...)
	db, err := OpenDatabase(r.t.Context(), cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = db.Close() })
	s, err := storesOf(db)
	if err != nil {
		r.t.Fatal(err)
	}
	p, err := newParts(r.t.Context(), cfg, r.log, db, s)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(p.conns.Close)
	keys, err := LoadKeys(r.t.Context(), cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	m, err := assemble(cfg, r.log, s, keys, p)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(m.client.Close)
	return m, p
}

// take takes n posts of two authors through the process, and returns the posts.
func (r *testRelay) take(m *modules, n int) (posts []string) {
	r.t.Helper()
	for range n {
		r.next++
		actor := fmt.Sprintf("https://a.example/users/%d", r.next%2)
		post := fmt.Sprintf("%s/%d", actor, r.next)
		body := fmt.Sprintf(`{"id":"%s/create","type":"Create","actor":"%s","to":["https://www.w3.org/ns/activitystreams#Public"],`+
			`"object":{"id":"%s","type":"Note","attributedTo":"%s","content":"hello"}}`, post, actor, post, actor)
		out, err := m.activity.Intake.Take(r.t.Context(), []byte(body), intakedomain.Sender{Host: "a.example"})
		if err != nil || out.Drop != "" || out.Duplicate {
			r.t.Fatalf("%s: %+v %v", post, out, err)
		}
		posts = append(posts, post)
	}
	return posts
}

// arrived waits until the receiver has the posts, each once and those of one author in order.
func (r *testRelay) arrived(want []string) {
	r.t.Helper()
	kerneltest.Eventually(r.t, "the posts arrive", func() bool { return len(r.recv.posts()) >= len(want) })
	got := r.recv.posts()
	byAuthor := func(posts []string) map[string][]string {
		m := map[string][]string{}
		for _, p := range posts {
			a := p[:strings.LastIndex(p, "/")]
			m[a] = append(m[a], p)
		}
		return m
	}
	if g, w := fmt.Sprint(byAuthor(got)), fmt.Sprint(byAuthor(want)); g != w {
		r.t.Fatalf("got  %s\nwant %s", g, w)
	}
}

// serve runs a process until the returned function is called.
func (r *testRelay) serve(env ...string) (stop func()) {
	r.t.Helper()
	signal, ended := r.start(env...)
	return func() { signal(); ended() }
}

// start runs a process until signal is called, and ended waits for its end.
func (r *testRelay) start(env ...string) (signal, ended func()) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	cfg := r.config(env...)
	go func() { served <- Serve(ctx, cfg, r.log) }()
	return cancel, sync.OnceFunc(func() {
		if err := kerneltest.Receive(r.t, "the process stops", served); err != nil {
			r.t.Errorf("the process ended with %v", err)
		}
	})
}

// TestBrokers takes posts in one process and delivers them from another, with the brokers in each of their parts.
func TestBrokers(t *testing.T) {
	brokertest.PubSub(t)
	brokertest.AWS(t)
	nats, valkey := "RELAY_NATS_URL="+os.Getenv("RELAY_TEST_NATS_URL"), "RELAY_VALKEY_URL="+os.Getenv("RELAY_TEST_VALKEY_URL")
	for name, env := range map[string][]string{
		"database": nil,
		"nats":     {"RELAY_LOG=nats", "RELAY_WAKE=nats", nats, "RELAY_NATS_REPLICAS=1"},
		"valkey":   {"RELAY_LOG_CACHE=valkey", "RELAY_WAKE=valkey", "RELAY_LIMITS=valkey", valkey},
		"mixed":    {"RELAY_LOG=nats", "RELAY_WAKE=valkey", "RELAY_LIMITS=valkey", nats, valkey, "RELAY_NATS_REPLICAS=1"},
		"pubsub":   {"RELAY_INLET=pubsub", "RELAY_WAKE=pubsub", "RELAY_PUBSUB_PROJECT=relay-test", "RELAY_PUBSUB_REGION=local"},
		"aws":      {"RELAY_INLET=aws", "RELAY_WAKE=aws"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestRelay(t, env...)
			if err := ApplyBrokers(t.Context(), r.config(), r.log); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.Join(env, " "), "LOG=nats") {
				t.Cleanup(func() { brokertest.RemoveStreams(t, r.config().Brokers.Name) })
			}
			web, parts := r.process("RELAY_ROLES=intake")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go parts.bell.Run(ctx)
			stop := r.serve("RELAY_ROLES=delivery")
			defer stop()
			want := r.take(web, 12)
			r.arrived(want)
			stop()
			// What is taken while no process delivers goes out once one does.
			want = append(want, r.take(web, 6)...)
			defer r.serve("RELAY_ROLES=delivery")()
			r.arrived(want)
		})
	}
}

// A process that is told to stop while a participant still answers ends what it is sending and keeps its position, so
// that the next one does not send it again (NFR-REL-6).
func TestStopWhileSending(t *testing.T) {
	r := newTestRelay(t)
	web, parts := r.process("RELAY_ROLES=intake")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go parts.bell.Run(ctx)
	answer := make(chan struct{})
	r.recv.holds = answer
	signal, ended := r.start("RELAY_ROLES=delivery")
	want := r.take(web, 2)
	r.arrived(want)
	signal()
	close(answer) // only once the process was told to stop
	ended()
	want = append(want, r.take(web, 2)...)
	defer r.serve("RELAY_ROLES=delivery")()
	r.arrived(want)
}

// A pass does within one request what the loops do.
func TestPass(t *testing.T) {
	r := newTestRelay(t)
	m, _ := r.process()
	again := 0
	stop := make(chan struct{})
	p := &pass{m: m, wake: func() { again++ }, stop: stop}
	want := r.take(m, 10)
	if err := p.work(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.arrived(want)
	if again != 0 {
		t.Fatal("nothing was left")
	}
	want = append(want, r.take(m, 2)...)
	if err := p.patrol(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.arrived(want)
	// A process that stops leaves the rest to another.
	close(stop)
	r.take(m, 1)
	if err := p.work(t.Context()); err != nil || again != 1 {
		t.Fatal(again, err)
	}
	if n := len(r.recv.posts()); n != len(want) {
		t.Fatalf("%d posts", n)
	}
}

// A process that works only within requests delivers when it is called, and only for who may call.
func TestPush(t *testing.T) {
	brokertest.PubSub(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	r := newTestRelay(t, "RELAY_INLET=pubsub", "RELAY_WAKE=pubsub", "RELAY_PUBSUB_PROJECT=relay-test", "RELAY_PUBSUB_REGION=local",
		"RELAY_PUSH_URL=https://push.example", "RELAY_PUSH_SERVICE_ACCOUNT=push@relay-test.iam.gserviceaccount.com")
	if err := ApplyBrokers(t.Context(), r.config(), r.log); err != nil {
		t.Fatal(err)
	}
	// A connection that was made ahead and not used would hold up the end of the server.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	call := func(path, body string) int {
		t.Helper()
		status := 0
		kerneltest.Eventually(t, "the process answers", func() bool {
			q, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			q.Header.Set("Authorization", "Bearer token")
			res, err := client.Do(q)
			if err != nil {
				return false
			}
			_ = res.Body.Close()
			status = res.StatusCode
			return true
		})
		return status
	}
	// The token is not of Google.
	stop := r.serve("RELAY_LISTEN="+addr, "RELAY_ROLES=delivery")
	if s := call(push.WakePath, "{}"); s != http.StatusForbidden {
		t.Fatalf("a call of anyone: %d", s)
	}
	stop()

	verifyForTests = func(context.Context, string) error { return nil }
	defer func() { verifyForTests = nil }()
	stop = r.serve("RELAY_LISTEN="+addr, "RELAY_ROLES=delivery")
	defer func() { stop() }()
	r.recv.expect(false) // but while a request to work is in hand
	var want []string
	for n := range 3 {
		actor := "https://a.example/users/1"
		post := fmt.Sprintf("%s/%d", actor, n)
		id, _ := uuid.NewV7()
		data, err := recordlog.Encode(kernel.Record{ID: id.String(), Partition: kernel.PartitionOf(actor), Kind: kernel.Create, Activity: post + "/create", Actor: actor,
			Object: post, Sender: "a.example", Visibility: kernel.Public, Signatures: kernel.Signatures{LD: kernel.Absent, Proof: kernel.Absent}, Body: []byte("{}")})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]any{"message": map[string]any{"data": data, "publishTime": time.Now()}, "subscription": "s"})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // Pub/Sub may bring one twice
			if s := call(push.RecordsPath, string(body)); s != http.StatusNoContent {
				t.Fatal(s)
			}
		}
		want = append(want, post)
	}
	// A process that finds them in the log when it starts leaves them too: one that delivered on its own would begin
	// with them, and end what it began when it stops. It may be stopped before it begins, hence more than once.
	for range 5 {
		stop()
		stop = r.serve("RELAY_LISTEN="+addr, "RELAY_ROLES=delivery")
		if s := call(push.WakePath+"/none", ""); s != http.StatusNotFound {
			t.Fatal(s)
		}
	}
	r.recv.expect(true)
	if s := call(push.WakePath, "{}"); s != http.StatusNoContent {
		t.Fatal(s)
	}
	r.recv.expect(false)
	r.arrived(want)
	if s := call(push.PatrolPath, ""); s != http.StatusNoContent {
		t.Fatal(s)
	}
	stop()
	if r.recv.stray != 0 {
		t.Fatalf("%d posts went out with no request to send them in", r.recv.stray)
	}
}

// The log goes to NATS and back with what was not delivered, and a relay does not start on the wrong one.
func TestMoveLog(t *testing.T) {
	nats := []string{"RELAY_NATS_URL=" + os.Getenv("RELAY_TEST_NATS_URL"), "RELAY_NATS_REPLICAS=1"}
	r := newTestRelay(t)
	m, _ := r.process()
	want := r.take(m, 5)
	stop := r.serve()
	r.arrived(want)
	stop()
	want = append(want, r.take(m, 5)...)

	toNATS := append(slices.Clone(nats), "RELAY_LOG=nats")
	move := func(env []string) error { return MoveLog(t.Context(), r.config(env...), r.log, false) }
	if err := Serve(t.Context(), r.config(toNATS...), r.log); err == nil {
		t.Fatal("started without the streams")
	}
	if err := ApplyBrokers(t.Context(), r.config(toNATS...), r.log); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { brokertest.RemoveStreams(t, r.config().Brokers.Name) })
	if err := Serve(t.Context(), r.config(toNATS...), r.log); !errors.Is(err, ErrLog) {
		t.Fatalf("started on another log: %v", err)
	}
	if err := move(toNATS); err != nil {
		t.Fatal(err)
	}
	if err := Serve(t.Context(), r.config(), r.log); !errors.Is(err, ErrLog) {
		t.Fatalf("started on the log that the records left: %v", err)
	}
	if err := move(toNATS); err == nil {
		t.Fatal("moved twice")
	}
	stop = r.serve(toNATS...)
	r.arrived(want)
	// A process that runs is not to lose its log.
	if err := move(nats); err == nil || !strings.Contains(err.Error(), "stop them first") {
		t.Fatalf("moved under a process that runs: %v", err)
	}
	stop()
	n, _ := r.process(toNATS...)
	want = append(want, r.take(n, 5)...)
	if err := move(nats); err != nil {
		t.Fatal(err)
	}
	stop = r.serve()
	defer stop()
	r.arrived(want)
}

// A relay in SQLite goes on in PostgreSQL with what it had not delivered.
func TestCopyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	old := newTestRelay(t, "RELAY_DATABASE=sqlite", "RELAY_DATABASE_URL="+path)
	m, _ := old.process()
	want := old.take(m, 5)
	stop := old.serve()
	old.arrived(want)
	new := &testRelay{t: t, recv: old.recv, log: old.log, next: 10, env: append(slices.Clone(old.env), "RELAY_DATABASE=postgres", "RELAY_DATABASE_URL="+dbtest.PostgresURL(t))}
	if err := CopyDatabase(t.Context(), new.config(), path, old.log); err == nil || !strings.Contains(err.Error(), "stop them first") {
		t.Fatalf("copied from under a process that runs: %v", err)
	}
	stop()
	want = append(want, old.take(m, 5)...)
	if err := CopyDatabase(t.Context(), new.config(), path, old.log); err == nil {
		t.Fatal("copied without the schema")
	}
	db, err := OpenDatabase(t.Context(), new.config())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.ApplySchema(t.Context(), old.log, false); err != nil {
		t.Fatal(err)
	}
	if err := CopyDatabase(t.Context(), new.config(), path+"x", old.log); err == nil {
		t.Fatal("copied what is not there")
	}
	if err := CopyDatabase(t.Context(), new.config(), path, old.log); err != nil {
		t.Fatal(err)
	}
	defer new.serve()()
	n, _ := new.process()
	want = append(want, new.take(n, 5)...)
	new.arrived(want)
}
