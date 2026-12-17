// SPDX-License-Identifier: AGPL-3.0-only

package deliverytest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/attribute"
	app "github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
)

// Worker checks the delivery on a real store and log, on a new database for each part.
func Worker(t *testing.T, open func(t *testing.T) Env) {
	for name, f := range map[string]func(*testing.T, *bench){
		"order": order, "not well": notWell, "refused": refused, "pause": autoPause, "stuck": stuck, "flaky": flaky, "failing together": failingTogether, "failing in front": failingInFront, "stuck in many leases": stuckMany, "hanging": hanging, "empty groups": empty, "failing alone": failingAlone,
		"reservation": reservation, "paused": paused, "retention": retention, "since": since,
		"conditions": conditions, "edits": edits, "relay condition": relayConditioned, "unknown": unknown, "moves": moves,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f(t, newBench(t, open(t)))
		})
	}
}

// answer is how a fake participant answers one post.
type answer func(body map[string]any) (status int, header http.Header)

// bench is a delivery with fake participants.
type bench struct {
	env      Env
	worker   *app.Worker
	reserver *app.Reserver
	patrol   *app.Patrol
	filler   *attribute.Filler

	mu        sync.Mutex
	targets   app.Targets
	answers   map[string]answer
	got       map[string][]string // the ids of what each participant took, in the order it did
	tries     map[string]int
	paused    []string
	retention time.Duration
	condition filter.Condition    // the relay's
	fetched   map[string][]string // the hashtags of the posts that fetches find, by URI; others fail
	// still is what the worker takes for the time; zero: what it is.
	still time.Time
}

func newBench(t *testing.T, e Env) *bench {
	b := &bench{env: e, targets: app.Targets{}, answers: map[string]answer{}, got: map[string][]string{}, tries: map[string]int{}, retention: 72 * time.Hour}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		logger = slog.New(slog.NewTextHandler(writer{t}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	targets := func(context.Context) (app.Targets, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		out := app.Targets{}
		for k, v := range b.targets {
			out[k] = v
		}
		return out, nil
	}
	retention := func(context.Context) (time.Duration, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.retention, nil
	}
	b.worker = &app.Worker{
		Store: e.Store, Log: e.Log, Targets: targets, Post: poster{b}, Slots: slots{},
		Relay:  delivery.Relay{Actor: "https://relay.example/actor", Followers: "https://relay.example/followers", Host: "relay.example"},
		Pause:  b.pause,
		Logger: logger, Retention: retention,
		Condition: func(context.Context) (filter.Condition, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.condition.Normalized(), nil
		},
		Attributes: e.Attributes,
		Now: func() time.Time {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.still.IsZero() {
				return time.Now()
			}
			return b.still
		},
	}
	b.reserver = &app.Reserver{Worker: b.worker}
	b.patrol = &app.Patrol{Store: e.Store, Log: e.Log, Targets: targets, Retention: retention, Filled: e.Attributes.Filled, Logger: logger}
	b.filler = &attribute.Filler{Store: e.Attributes, Log: e.Log, Logger: logger,
		Fetch: func(_ context.Context, uri string) ([]byte, error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			tags, ok := b.fetched[uri]
			if !ok {
				return nil, fmt.Errorf("%s: not found", uri)
			}
			return json.Marshal(note(uri, tags))
		},
		InUse:     func(context.Context) (bool, error) { return true, nil },
		Retention: func(context.Context) (time.Duration, error) { return time.Hour, nil },
	}
	return b
}

// note is a post with hashtags.
func note(uri string, tags []string) map[string]any {
	var ts []map[string]string
	for _, tag := range tags {
		ts = append(ts, map[string]string{"type": "Hashtag", "name": "#" + tag})
	}
	return map[string]any{"id": uri, "type": "Note", "tag": ts}
}

// fill reads the attributes of every post in the log.
func (b *bench) fill(t *testing.T) {
	t.Helper()
	for range 100 {
		moved, err := b.filler.Once(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !moved {
			return
		}
	}
	t.Fatal("the filler does not settle")
}

type writer struct{ t *testing.T }

func (w writer) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(p)))
	return len(p), nil
}

type slots struct{}

func (slots) Acquire(context.Context, string, int, time.Duration) (func(), error) {
	return func() {}, nil
}

type poster struct{ b *bench }

func (p poster) Post(_ context.Context, inbox string, body []byte) (*outbound.Response, error) {
	host := strings.TrimSuffix(strings.TrimPrefix(inbox, "https://"), "/inbox")
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	p.b.mu.Lock()
	a := p.b.answers[host]
	p.b.tries[host]++
	p.b.mu.Unlock()
	status, header := http.StatusAccepted, http.Header{}
	if a != nil {
		status, header = a(doc)
		if header == nil {
			header = http.Header{}
		}
	}
	if status/100 == 2 {
		p.b.mu.Lock()
		p.b.got[host] = append(p.b.got[host], idOf(doc))
		p.b.mu.Unlock()
	}
	return &outbound.Response{Status: status, Header: header, Body: []byte("answer")}, nil
}

// idOf names what was sent: the activity's id, or the object of the relay's Announce.
func idOf(doc map[string]any) string {
	if actor, _ := doc["actor"].(string); actor == "https://relay.example/actor" {
		return fmt.Sprint(doc["object"])
	}
	return fmt.Sprint(doc["id"])
}

func (b *bench) pause(_ context.Context, host string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.paused = append(b.paused, host)
	t := b.targets[host]
	t.Sending = false
	b.targets[host] = t
	return nil
}

func (b *bench) join(host string, caps delivery.Capabilities) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.targets[host] = app.Target{Host: host, Inbox: "https://" + host + "/inbox", Caps: caps, Since: time.Now().Add(-time.Minute), Sending: true}
}

func (b *bench) set(host string, f func(*app.Target)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.targets[host]
	f(&t)
	b.targets[host] = t
}

// later has the duration pass, for the database and for what the bench tells of the participants.
func (b *bench) later(by time.Duration) {
	b.env.Rewind(by)
	b.mu.Lock()
	defer b.mu.Unlock()
	for host, t := range b.targets {
		t.Since = t.Since.Add(-by)
		t.Moves = slices.Clone(t.Moves)
		for i := range t.Moves {
			t.Moves[i].At = t.Moves[i].At.Add(-by)
		}
		b.targets[host] = t
	}
}

// between returns a time after everything that the log has taken, and before everything that it takes from now on.
func (b *bench) between(t *testing.T) time.Time {
	t.Helper()
	if !b.env.Stamped {
		b.later(20 * time.Second)
		return time.Now().Add(-10 * time.Second)
	}
	tails, err := b.env.Log.Tails(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var last time.Time
	for p, tail := range tails {
		recs, err := b.env.Log.Read(t.Context(), p, tail-1, 1)
		if err != nil || len(recs) != 1 {
			t.Fatal(recs, err)
		}
		if at := recs[0].Received; at.After(last) {
			last = at
		}
	}
	return last.Add(time.Nanosecond)
}

func (b *bench) answer(host string, a answer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers[host] = a
}

func (b *bench) triesOf(host string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tries[host]
}

func (b *bench) pausedHosts() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.paused)
}

func (b *bench) received(host string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.got[host])
}

// post appends a post of an author to the log, and returns its id.
func (b *bench) post(t *testing.T, kind kernel.Kind, sender, author string, n int) string {
	t.Helper()
	actor := "https://" + sender + "/users/" + author
	id := fmt.Sprintf("%s/posts/%d/%s", actor, n, kind)
	body, _ := json.Marshal(map[string]any{"id": id, "type": "Create", "actor": actor})
	_, err := b.env.Log.Append(t.Context(), []kernel.Record{{
		ID: fmt.Sprintf("0190a000-0000-7000-8000-%012d", n), Partition: kernel.PartitionOf(actor), Kind: kind,
		Activity: id, Actor: actor, Object: fmt.Sprintf("%s/notes/%d", actor, n), Sender: sender, Visibility: kernel.Public,
		Signatures: kernel.Signatures{LD: kernel.Valid, Proof: kernel.Absent}, Body: body,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// runStill is run while no time passes for the worker: however slow the machine is, what fails meanwhile is not tried
// again.
func (b *bench) runStill(t *testing.T) {
	t.Helper()
	b.runAt(t, time.Now())
}

// runAt is run while the worker's clock stands at a time.
func (b *bench) runAt(t *testing.T, at time.Time) {
	t.Helper()
	still := func(at time.Time) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.still = at
	}
	still(at)
	defer still(time.Time{})
	b.run(t)
}

// run delivers until nothing moves.
func (b *bench) run(t *testing.T) {
	t.Helper()
	for range 200 {
		moved, err := b.worker.Once(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if !moved {
			return
		}
	}
	t.Fatal("the delivery does not settle")
}

// runAsDue is run just after the next try of a participant has come: not so late that a record that failed is tried
// for want of another (MinBackoff later).
func (b *bench) runAsDue(t *testing.T, host string) {
	t.Helper()
	b.later(time.Hour) // the database has its own clock
	ov, err := b.env.Store.Overview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b.runAt(t, ov.Health[host].NextTry.Add(delivery.MinBackoff/2))
}

// inOrder checks that a participant took each id once, and those of one author in the order given.
func inOrder(t *testing.T, got []string, want ...[]string) {
	t.Helper()
	seen := map[string]int{}
	for i, id := range got {
		if _, ok := seen[id]; ok {
			t.Fatalf("%s twice: %v", id, got)
		}
		seen[id] = i
	}
	n := 0
	for _, ids := range want {
		n += len(ids)
		for i, id := range ids {
			at, ok := seen[id]
			if !ok {
				t.Fatalf("%s not taken: %v", id, got)
			}
			if i > 0 && at < seen[ids[i-1]] {
				t.Fatalf("%s before %s: %v", id, ids[i-1], got)
			}
		}
	}
	if len(got) != n {
		t.Fatalf("took %d, want %d: %v", len(got), n, got)
	}
}

var misskey = delivery.CapabilitiesOf("misskey", "")

// order: every participant takes every record but its own, once, those of an author in order, and the groups
// catch up with the log.
func order(t *testing.T, b *bench) {
	for _, h := range []string{"a.example", "b.example", "c.example", "s.example"} {
		b.join(h, misskey)
	}
	b.answer("c.example", func(map[string]any) (int, http.Header) { return http.StatusOK, nil })
	authors := map[string][]string{}
	for n := range 30 {
		author := fmt.Sprintf("u%d", n%3)
		authors[author] = append(authors[author], b.post(t, kernel.Create, "s.example", author, n+1))
	}
	b.run(t)
	for _, h := range []string{"a.example", "b.example", "c.example"} {
		inOrder(t, b.received(h), authors["u0"], authors["u1"], authors["u2"])
	}
	if got := b.received("s.example"); len(got) != 0 {
		t.Fatalf("the sender took its own: %v", got)
	}
	if n := b.triesOf("c.example"); n != 30 {
		t.Fatalf("%d sends for 30 records", n)
	}
	ov, err := b.env.Store.Overview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tails, _ := b.env.Log.Tails(t.Context())
	ts, _ := b.worker.Targets(t.Context())
	for g := range delivery.AllGroups {
		lag := int64(0)
		if len(ts.Serving(g)) == 0 {
			lag = app.EmptyLag // follows now and then
		}
		for p, tail := range tails {
			if ov.Positions[[2]int{g, p}]+lag < tail {
				t.Fatalf("group %d at %d in %d, the tail is %d", g, ov.Positions[[2]int{g, p}], p, tail)
			}
		}
	}
	if len(ov.Detached) != 0 || len(ov.Health) != 0 {
		t.Fatalf("%+v", ov)
	}
	// Nothing more to do.
	if moved, err := b.worker.Once(t.Context(), nil); err != nil || moved {
		t.Fatal(moved, err)
	}
}

// notWell: a participant that fails is put out of its group; the others go on. When its time comes it gets one
// record, then the rest, each once and in order, and is put back.
func notWell(t *testing.T, b *bench) {
	b.join("a.example", misskey)
	b.join("x.example", misskey)
	// First the records of one author fail, so that those of the other may have gone before; then all; then none.
	var sick atomic.Int32
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if s := sick.Load(); s == 1 || s == 0 && strings.Contains(idOf(doc), "/u0/") {
			return http.StatusServiceUnavailable, http.Header{"Retry-After": {"30"}}
		}
		return http.StatusAccepted, nil
	})
	authors := map[string][]string{}
	began := time.Now()
	for n := range 20 {
		author := fmt.Sprintf("u%d", n%2)
		authors[author] = append(authors[author], b.post(t, kernel.Create, "s.example", author, n+1))
	}
	b.runStill(t)
	inOrder(t, b.received("a.example"), authors["u0"], authors["u1"])
	ov, err := b.env.Store.Overview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h := ov.Health["x.example"]
	if len(ov.Detached["x.example"]) == 0 || h.Failures != 1 || h.Reason != "status 503" || h.NextTry.Sub(began) < 20*time.Second {
		t.Fatalf("%+v", ov)
	}
	// More records: the group goes on without it.
	for n := 20; n < 24; n++ {
		author := fmt.Sprintf("u%d", n%2)
		authors[author] = append(authors[author], b.post(t, kernel.Create, "s.example", author, n+1))
	}
	b.runStill(t)
	inOrder(t, b.received("a.example"), authors["u0"], authors["u1"])
	before := len(b.received("x.example"))
	// Its time comes while it is still not well: one try, no more.
	sick.Store(1)
	b.later(time.Hour)
	tries := b.triesOf("x.example")
	b.runStill(t)
	if b.triesOf("x.example") != tries+1 || len(b.received("x.example")) != before {
		t.Fatalf("%d tries, %d taken", b.triesOf("x.example")-tries, len(b.received("x.example"))-before)
	}
	sick.Store(2)
	b.later(time.Hour)
	b.run(t)
	inOrder(t, b.received("x.example"), authors["u0"], authors["u1"])
	if ov, err := b.env.Store.Overview(t.Context()); err != nil || len(ov.Detached) != 0 || ov.Health["x.example"].Failures != 0 {
		t.Fatalf("%+v %v", ov, err)
	}
}

// empty: the groups without members follow the log too, some way behind, so that it can be trimmed.
func empty(t *testing.T, b *bench) {
	b.join("x.example", misskey)
	for n := range app.EmptyLag + 10 {
		b.post(t, kernel.Create, "s.example", "u0", n)
	}
	b.run(t)
	floors, err := b.env.Store.Floors(t.Context(), delivery.AllGroups)
	if err != nil {
		t.Fatal(err)
	}
	if len(floors) == 0 || len(b.received("x.example")) != app.EmptyLag+10 {
		t.Fatalf("%v, %d came", floors, len(b.received("x.example")))
	}
}

// silent is a bell that never rings: the worker looks by itself.
type silent struct{}

func (silent) Wake(wake.Topic)                                  {}
func (silent) Woken(wake.Topic) <-chan struct{}                 { return nil }
func (silent) Tell(wake.Topic)                                  {}
func (silent) Told(wake.Topic, <-chan struct{}) <-chan struct{} { return nil }

// hanging: a participant that answers nothing holds up neither the others of its group nor those that are out of it.
func hanging(t *testing.T, b *bench) {
	group := delivery.GroupOf("x.example", false)
	others := []string{}
	for n := 0; len(others) < 2; n++ {
		if host := fmt.Sprintf("o%d.example", n); delivery.GroupOf(host, false) == group {
			others = append(others, host)
		}
	}
	for _, host := range append([]string{"x.example"}, others...) {
		b.join(host, misskey)
	}
	release := make(chan struct{})
	b.answer("x.example", func(map[string]any) (int, http.Header) { <-release; return http.StatusAccepted, nil })
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		b.worker.Run(t.Context(), stop, silent{})
	}()
	want := map[string][]string{}
	for n := range 3 {
		for a := range 4 {
			author := fmt.Sprintf("u%d", a)
			want[author] = append(want[author], b.post(t, kernel.Create, "s.example", author, 10*n+a))
		}
		for _, host := range others {
			kerneltest.Eventually(t, host+" gets the posts", func() bool { return len(b.received(host)) >= 4*(n+1) })
		}
	}
	if len(b.received("x.example")) != 0 {
		t.Error("it answered")
	}
	close(release)
	close(stop)
	<-done
	b.run(t)
	for _, host := range append([]string{"x.example"}, others...) {
		inOrder(t, b.received(host), want["u0"], want["u1"], want["u2"], want["u3"])
	}
	if ov, err := b.env.Store.Overview(t.Context()); err != nil || len(ov.Detached) != 0 {
		t.Fatalf("%+v %v", ov.Detached, err)
	}
}

// failingAlone: a record that fails while others go through holds up its author's only, and the participant is well.
func failingAlone(t *testing.T, b *bench) {
	// One lease has every partition, so that the others are there to tell.
	if err := b.env.Store.SetWidth(t.Context(), kernel.Partitions); err != nil {
		t.Fatal(err)
	}
	b.join("x.example", misskey)
	var bad atomic.Value
	bad.Store("")
	begun := make(chan struct{})
	begin := sync.OnceFunc(func() { close(begun) })
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if idOf(doc) == bad.Load() {
			begin()
			return http.StatusInternalServerError, nil
		}
		<-begun // the others go through after the one that fails was sent
		return http.StatusAccepted, nil
	})
	want := map[string][]string{}
	for a := range 8 {
		author := fmt.Sprintf("u%d", a)
		want[author] = append(want[author], b.post(t, kernel.Create, "s.example", author, a))
	}
	bad.Store(want["u0"][0])
	b.run(t)
	if got := b.received("x.example"); len(got) != 7 {
		t.Fatalf("%d came", len(got))
	}
	if ov, err := b.env.Store.Overview(t.Context()); err != nil || ov.Health["x.example"].Failures != 0 || len(ov.Health["x.example"].Failing) != 1 {
		t.Fatalf("%+v %v", ov.Health, err)
	}
	bad.Store("") // it passes after all: nothing is lost
	for range 3 {
		b.later(time.Hour)
		b.run(t)
	}
	var all [][]string
	for _, w := range want {
		all = append(all, w)
	}
	inOrder(t, b.received("x.example"), all...)
}

// refused: a record refused for good is given up, counted with the answer, and the next goes.
func refused(t *testing.T, b *bench) {
	b.join("x.example", misskey)
	var ids []string
	for n := range 5 {
		ids = append(ids, b.post(t, kernel.Create, "s.example", "u0", n+1))
	}
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if idOf(doc) == ids[2] {
			return http.StatusGone, nil
		}
		return http.StatusAccepted, nil
	})
	b.run(t)
	inOrder(t, b.received("x.example"), append(slices.Clone(ids[:2]), ids[3:]...))
	rep, err := b.env.Store.Report(t.Context(), "x.example")
	if err != nil || rep.Taken.IsZero() || rep.Counts[app.Refused] != 1 || len(rep.Recent) != 1 || rep.Recent[0].Activity != ids[2] ||
		rep.Recent[0].Response != "status 410: answer" {
		t.Fatalf("%+v %v", rep, err)
	}
	if ov, _ := b.env.Store.Overview(t.Context()); len(ov.Detached) != 0 {
		t.Fatalf("%+v", ov.Detached)
	}
}

// autoPause: a participant that refuses every new post is paused for the operator to see, not removed.
func autoPause(t *testing.T, b *bench) {
	b.join("x.example", misskey)
	b.answer("x.example", func(map[string]any) (int, http.Header) { return http.StatusForbidden, nil })
	for n := range delivery.RefusalsToPause - 1 {
		b.post(t, kernel.Create, "s.example", fmt.Sprintf("u%d", n%5), n+1)
	}
	b.run(t)
	if len(b.pausedHosts()) != 0 {
		t.Fatal("paused too soon")
	}
	b.post(t, kernel.Create, "s.example", "u0", 1000)
	b.run(t)
	if p := b.pausedHosts(); len(p) != 1 || p[0] != "x.example" {
		t.Fatalf("paused %v", p)
	}
	// Then nothing more is sent to it: what comes waits for it.
	tries := b.triesOf("x.example")
	b.post(t, kernel.Create, "s.example", "u0", 1001)
	b.run(t)
	if b.triesOf("x.example") != tries {
		t.Fatal("sent to a paused participant")
	}
	if ov, _ := b.env.Store.Overview(t.Context()); len(ov.Detached["x.example"]) == 0 {
		t.Fatal("not out of its group")
	}
}

// stuck: one record that keeps failing while the others would go through is given up; the rest follow.
func stuck(t *testing.T, b *bench) {
	b.join("x.example", misskey)
	bad := b.post(t, kernel.Create, "s.example", "u0", 1)
	rest := map[string][]string{}
	for n := 2; n < 6; n++ {
		author := fmt.Sprintf("u%d", n%2+1)
		rest[author] = append(rest[author], b.post(t, kernel.Create, "s.example", author, n))
	}
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if idOf(doc) == bad {
			return http.StatusInternalServerError, nil
		}
		return http.StatusAccepted, nil
	})
	b.run(t)
	// The record of another author to tell the record's problem from the participant's: one taken after.
	rest["u1"] = append(rest["u1"], b.post(t, kernel.Create, "s.example", "u1", 6))
	// Each try comes after a wait; which partitions a lease takes first decides how many it needs.
	for range 4 * delivery.StuckAfter {
		if rep, _ := b.env.Store.Report(t.Context(), "x.example"); rep.Counts[app.Stuck] > 0 {
			break
		}
		b.later(3 * time.Hour)
		b.run(t)
	}
	inOrder(t, b.received("x.example"), rest["u1"], rest["u2"])
	rep, err := b.env.Store.Report(t.Context(), "x.example")
	if err != nil || rep.Counts[app.Stuck] != 1 || rep.Recent[0].Activity != bad {
		t.Fatalf("%+v %v", rep, err)
	}
	if ov, _ := b.env.Store.Overview(t.Context()); len(ov.Detached) != 0 || ov.Health["x.example"].Failures != 0 {
		t.Fatalf("%+v", ov)
	}
}

// flaky: what fails by chance, as at a receiver of which a part is away, is not given up as soon as what always fails.
func flaky(t *testing.T, b *bench) {
	b.join("x.example", misskey)
	late := b.post(t, kernel.Create, "s.example", "u0", 1)
	var good []string
	tries := 0
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if idOf(doc) == late {
			if tries++; tries < delivery.AwayAfter {
				return http.StatusServiceUnavailable, nil
			}
		}
		return http.StatusAccepted, nil
	})
	for n := 2; tries < delivery.AwayAfter && n < 10*delivery.AwayAfter; n++ {
		good = append(good, b.post(t, kernel.Create, "s.example", "u1", n))
		b.run(t)
		b.later(3 * time.Hour)
	}
	b.run(t)
	inOrder(t, b.received("x.example"), []string{late}, good)
	if rep, err := b.env.Store.Report(t.Context(), "x.example"); err != nil || len(rep.Counts) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
}

// failingTogether: records of many authors that fail with nothing beside them make the participant not well, and all of
// them are known for it: the next try is with another author's, so that it is well again after the first wait.
func failingTogether(t *testing.T, b *bench) {
	if err := b.env.Store.SetWidth(t.Context(), kernel.Partitions); err != nil {
		t.Fatal(err)
	}
	b.join("x.example", misskey)
	bad := map[string]bool{}
	const many = delivery.UnwellAfter // after so many no more is tried
	for n := range many {
		bad[b.post(t, kernel.Create, "s.example", fmt.Sprintf("bad%d", n), n)] = true
	}
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if bad[idOf(doc)] {
			return http.StatusInternalServerError, nil
		}
		return http.StatusAccepted, nil
	})
	b.runStill(t)
	ov, err := b.env.Store.Overview(t.Context())
	if h := ov.Health["x.example"]; err != nil || h.Failures != 1 || len(h.Failing) != many {
		t.Fatalf("%+v %v", h, err)
	}
	good := b.post(t, kernel.Create, "s.example", "good", many)
	b.runAsDue(t, "x.example")
	inOrder(t, b.received("x.example"), []string{good})
	if ov, err = b.env.Store.Overview(t.Context()); err != nil || ov.Health["x.example"].Failures != 0 {
		t.Fatalf("%+v %v", ov.Health, err)
	}
}

// failingInFront: an author whose record fails fills what is read of a partition. Another author's further on tells that
// the participant is well, and from then on the failures of the first count for its record only.
func failingInFront(t *testing.T, b *bench) {
	if err := b.env.Store.SetWidth(t.Context(), kernel.Partitions); err != nil {
		t.Fatal(err)
	}
	b.join("x.example", misskey)
	actor := func(a string) int { return kernel.PartitionOf("https://s.example/users/" + a) }
	other := ""
	for n := 0; other == ""; n++ {
		if a := fmt.Sprintf("other%d", n); actor(a) == actor("bad") {
			other = a
		}
	}
	const behind = 100
	bad := b.post(t, kernel.Create, "s.example", "bad", 0)
	var rest []string
	for n := range behind {
		rest = append(rest, b.post(t, kernel.Create, "s.example", "bad", n+1))
	}
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if idOf(doc) == bad {
			return http.StatusInternalServerError, nil
		}
		return http.StatusAccepted, nil
	})
	b.runStill(t)
	good := b.post(t, kernel.Create, "s.example", other, behind+1)
	b.runAsDue(t, "x.example")
	inOrder(t, b.received("x.example"), []string{good})
	for range 2 * delivery.StuckAfter {
		if rep, err := b.env.Store.Report(t.Context(), "x.example"); err != nil {
			t.Fatal(err)
		} else if rep.Counts[app.Stuck] > 0 {
			break
		}
		if ov, err := b.env.Store.Overview(t.Context()); err != nil || ov.Health["x.example"].Failures > 1 {
			t.Fatalf("%+v %v", ov.Health, err)
		}
		b.later(time.Hour)
		b.run(t)
	}
	b.later(time.Hour)
	b.run(t)
	inOrder(t, b.received("x.example"), rest, []string{good})
	if ov, err := b.env.Store.Overview(t.Context()); err != nil || len(ov.Detached) != 0 || ov.Health["x.example"].Failures != 0 {
		t.Fatalf("%+v %v", ov, err)
	}
}

// stuckMany: records that keep failing in many leases are each given up, though the leases try them in turns.
func stuckMany(t *testing.T, b *bench) {
	b.join("x.example", misskey)
	bad := map[string]bool{}
	var good [][]string
	for n := range 12 {
		bad[b.post(t, kernel.Create, "s.example", fmt.Sprintf("bad%d", n), 2*n)] = true
		good = append(good, []string{b.post(t, kernel.Create, "s.example", fmt.Sprintf("good%d", n), 2*n+1)})
	}
	b.answer("x.example", func(doc map[string]any) (int, http.Header) {
		if bad[idOf(doc)] {
			return http.StatusInternalServerError, nil
		}
		return http.StatusAccepted, nil
	})
	b.run(t)
	var rep app.Report
	for n := range 12 * 2 * delivery.StuckAfter {
		// What tells the records' problem from the participant's: others go on going through.
		good[n%12] = append(good[n%12], b.post(t, kernel.Create, "s.example", fmt.Sprintf("good%d", n%12), 100+n))
		if rep, _ = b.env.Store.Report(t.Context(), "x.example"); rep.Counts[app.Stuck] == 12 {
			break
		}
		b.later(3 * time.Hour)
		b.run(t)
	}
	if rep.Counts[app.Stuck] != 12 {
		t.Fatalf("%+v", rep.Counts)
	}
	b.later(3 * time.Hour)
	b.run(t)
	inOrder(t, b.received("x.example"), good...)
	if ov, err := b.env.Store.Overview(t.Context()); err != nil || len(ov.Health["x.example"].Failing) != 0 || len(ov.Detached["x.example"]) != 0 {
		t.Fatalf("%+v %+v %v", ov.Health, ov.Detached, err)
	}
}

// reservation: an edit from a server that caches its posts goes to one that fetches them again after a while, out
// of the group's order.
func reservation(t *testing.T, b *bench) {
	b.join("m.example", delivery.CapabilitiesOf("mastodon", ""))
	b.join("my.example", delivery.CapabilitiesOf("my", ""))
	edit := b.post(t, kernel.Update, "m.example", "u0", 1)
	later := b.post(t, kernel.Create, "m.example", "u0", 2)
	b.run(t)
	if got := b.received("my.example"); len(got) != 1 || got[0] != later {
		t.Fatalf("%v", got)
	}
	if n, err := b.reserver.Once(t.Context()); err != nil || n != 0 {
		t.Fatal("sent before its time", n, err)
	}
	b.later(delivery.EditDelay + time.Minute)
	if n, err := b.reserver.Once(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if got := b.received("my.example"); len(got) != 2 || got[1] != edit {
		t.Fatalf("%v", got)
	}
	if n, err := b.reserver.Once(t.Context()); err != nil || n != 0 {
		t.Fatal("sent twice", n, err)
	}
}

// paused: what comes while a participant is paused waits for it, and goes in order when it resumes.
func paused(t *testing.T, b *bench) {
	b.join("a.example", misskey)
	b.join("x.example", misskey)
	var ids []string
	ids = append(ids, b.post(t, kernel.Create, "s.example", "u0", 1))
	b.run(t)
	b.set("x.example", func(t *app.Target) { t.Sending = false })
	for n := 2; n < 6; n++ {
		ids = append(ids, b.post(t, kernel.Create, "s.example", "u0", n))
	}
	b.run(t)
	if got := b.received("x.example"); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	b.set("x.example", func(t *app.Target) { t.Sending = true })
	b.run(t)
	inOrder(t, b.received("x.example"), ids)
	inOrder(t, b.received("a.example"), ids)
}

// retention: what leaves the log before a participant had it is counted as given up.
func retention(t *testing.T, b *bench) {
	b.join("a.example", misskey)
	b.join("x.example", misskey)
	b.answer("x.example", func(map[string]any) (int, http.Header) { return http.StatusBadGateway, nil })
	for n := range 6 {
		b.post(t, kernel.Create, "s.example", "u0", n+1)
	}
	b.run(t)
	// While a participant is behind, the log keeps what it has not had.
	if err := b.patrol.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	p := kernel.PartitionOf("https://s.example/users/u0")
	if recs, _ := b.env.Log.Read(t.Context(), p, 0, 100); len(recs) != 6 {
		t.Fatalf("%d held", len(recs))
	}
	if b.env.Stamped {
		// No time can be moved there: the log is asked as if it were an hour after the end of the retention.
		b.mu.Lock()
		b.retention = -time.Hour
		b.mu.Unlock()
	} else {
		b.later(73 * time.Hour)
	}
	if err := b.patrol.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if recs, _ := b.env.Log.Read(t.Context(), p, 0, 100); len(recs) != 0 {
		t.Fatalf("%d held", len(recs))
	}
	b.answer("x.example", nil)
	b.later(time.Hour)
	b.run(t)
	if got := b.received("x.example"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	rep, err := b.env.Store.Report(t.Context(), "x.example")
	if err != nil || rep.Counts[app.Expired] != 6 {
		t.Fatalf("%+v %v", rep, err)
	}
	if ov, _ := b.env.Store.Overview(t.Context()); len(ov.Detached) != 0 {
		t.Fatalf("%+v", ov.Detached)
	}
	// A participant that leaves is forgotten.
	b.mu.Lock()
	delete(b.targets, "x.example")
	b.mu.Unlock()
	if err := b.patrol.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ov, _ := b.env.Store.Overview(t.Context()); len(ov.Known) != 1 || ov.Known[0] != "a.example" {
		t.Fatalf("%+v", ov.Known)
	}
}

// since: what was taken before a participant joined is not sent to it; what was taken after is, even when the
// delivery learns of it late, after the group went past.
func since(t *testing.T, b *bench) {
	b.join("a.example", misskey)
	old := b.post(t, kernel.Create, "s.example", "u0", 1)
	joined := b.between(t)
	fresh := b.post(t, kernel.Create, "s.example", "u0", 2)
	b.run(t)
	b.mu.Lock()
	b.targets["n.example"] = app.Target{Host: "n.example", Inbox: "https://n.example/inbox", Caps: misskey, Since: joined, Sending: true}
	b.mu.Unlock()
	later := b.post(t, kernel.Create, "s.example", "u0", 3)
	b.run(t)
	inOrder(t, b.received("a.example"), []string{old, fresh, later})
	inOrder(t, b.received("n.example"), []string{fresh, later})
	// Joining again starts again.
	again := b.between(t)
	b.set("n.example", func(t *app.Target) { t.Since = again })
	last := b.post(t, kernel.Create, "s.example", "u0", 4)
	b.run(t)
	inOrder(t, b.received("n.example"), []string{fresh, later, last})
}
