// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// The pace of the delivery.
const (
	// SendTimeout bounds one send: the client's time limit, again for the other scheme of signatures, and again for
	// the other key while the relay changes keys.
	SendTimeout = 100 * time.Second
	// Margin is kept between the end of a send and the end of the lease (ADR-0004 §2).
	Margin = 10 * time.Second
	// LeaseHold is how long a lease lasts from its last commit.
	LeaseHold = 3 * time.Minute
	// RoundTime is how long a worker keeps a lease before it gives it back (ADR-0004 §6).
	RoundTime = 10 * time.Second
	// RoundIdle is how often a group is looked at while only the participants out of it are sent to.
	RoundIdle = 500 * time.Millisecond
	// StopGrace is how long what is being sent has to end once the process is told to stop.
	StopGrace = 5 * time.Second
	// BatchSize is how many records of the log a batch reads, and BatchSends about how many sends it makes at most.
	BatchSize  = 256
	BatchSends = 8192
	// PerReceiver is how many records go to one participant at once, across the processes (ADR-0004 §3).
	PerReceiver = 8
	// InFlight is how many sends a process has going at once to the participants in the groups, and as many again to
	// those that are out of them: these may all hang.
	InFlight = 1024
	// TookInterval is how often the last success of a participant is kept, for the operator.
	TookInterval = time.Minute
)

// Poster posts signed activities.
type Poster interface {
	Post(ctx context.Context, inbox string, body []byte) (*outbound.Response, error)
}

// status is where a record stands for one participant.
type status uint8

const (
	pending   status = iota // to send, or failed in a way to send it again
	delivered               // taken
	refused                 // refused for good: given up
	reserved                // to send at a time (ADR-0004 §7)
	skipped                 // not for this participant
	already                 // done before, out of order: an exception (ADR-0004 §5)
)

// sent reports whether the participant has had the record: it is done, and kept as an exception when out of order.
func (s status) sent() bool { return s == delivered || s == refused || s == reserved || s == already }

// job is one record for one participant.
type job struct {
	rec      *kernel.Record
	choice   delivery.Choice
	status   status
	response string  // of a refusal
	failed   *Unwell // it failed, and nothing went through after
	alone    *Unwell // it failed while others went through
	waits    bool    // it failed of late, and its next try has not come
	stuck    bool    // given up as it kept failing while another author's record went through
}

// bodies makes each record's body in each form once (behavior.md §5.1).
type bodies struct {
	relay delivery.Relay
	mu    sync.Mutex
	made  map[bodyKey][]byte
}

type bodyKey struct {
	id   string
	form delivery.Form
}

func (b *bodies) of(r *kernel.Record, f delivery.Form) []byte {
	if f == delivery.AsOriginal {
		return r.Body
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.made == nil {
		b.made = map[bodyKey][]byte{}
	}
	k := bodyKey{r.ID, f}
	if body, ok := b.made[k]; ok {
		return body
	}
	body := delivery.Body(b.relay, *r, f)
	b.made[k] = body
	return body
}

// sender sends records to participants: one at a time per author, up to PerReceiver at once per participant.
type sender struct {
	post   Poster
	slots  limits.Slots
	now    func() time.Time
	flight chan struct{} // to the participants in the groups
	aside  chan struct{} // and to those out of them

	mu       sync.Mutex
	last     map[string]time.Time     // when each participant was last put in lately, at most once in TookInterval
	clocks   map[string]*clock        // by participant
	lately   []string                 // who took a record and is not written down yet
	fallback map[string]chan struct{} // the lower limit when the shared slots are not at hand (ADR-0004 §3)
	news     chan struct{}            // closed when the log has more
}

// listen returns what is closed when the process hears that the log has more.
func (s *sender) listen() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.news == nil {
		s.news = make(chan struct{})
	}
	return s.news
}

// tell tells those that listen.
func (s *sender) tell() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.news != nil {
		close(s.news)
		s.news = nil
	}
}

// clock counts how long a participant keeps this process waiting: the time with a request on the way to it, whichever
// round sent it. What a request waits for in this process is not the participant's: a turn to be sent or signed, or
// another round's turn.
type clock struct {
	mu                    sync.Mutex
	wire, asking, holding int // requests on the way, those that ask for a slot, and those that hold one
	since                 time.Time
	sum                   time.Duration
}

// runs tells whether the participant is waited for: also when a slot is asked for and all are held by other processes.
func (c *clock) runs() bool { return c.wire > 0 || c.asking > 0 && c.holding == 0 }

func (c *clock) move(wire, asking, holding int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	before := c.runs()
	c.wire, c.asking, c.holding = c.wire+wire, c.asking+asking, c.holding+holding
	switch after := c.runs(); {
	case after && !before:
		c.since = time.Now()
	case before && !after:
		c.sum += time.Since(c.since)
	}
}

func (c *clock) total() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runs() {
		return c.sum + time.Since(c.since)
	}
	return c.sum
}

func (s *sender) clock(host string) *clock {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.clocks[host]
	if c == nil {
		c = &clock{}
		s.clocks[host] = c
	}
	return c
}

// watch is what a group waits for of one participant in a batch. It holds what its requests take of the process's
// sends, to give it back when the group goes on without the participant.
type watch struct {
	clock *clock
	from  time.Duration // what the clock showed as the batch began
	turns atomic.Int64  // how many requests follow one another at the least

	mu sync.Mutex
	// left tells that the group went on: the rest goes as to those out of the groups.
	left  bool
	holds map[*sync.Once]func()
}

func (s *sender) watch(host string) *watch {
	c := s.clock(host)
	return &watch{clock: c, from: c.total()}
}

// total is how long the participant kept the group waiting.
func (w *watch) total() time.Duration { return w.clock.total() - w.from }

// hold takes note of a send that was taken, and returns what gives it back.
func (w *watch) hold(free func()) func() {
	if w == nil {
		return free
	}
	once := &sync.Once{}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.holds == nil {
		w.holds = map[*sync.Once]func(){}
	}
	w.holds[once] = free
	return func() {
		w.mu.Lock()
		delete(w.holds, once)
		w.mu.Unlock()
		once.Do(free)
	}
}

// leave gives back the sends that the requests on the way hold.
func (w *watch) leave() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.left = true
	for once, free := range w.holds {
		once.Do(free)
	}
	w.holds = nil
}

func (w *watch) gone() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.left
}

func newSender(post Poster, slots limits.Slots, now func() time.Time) *sender {
	return &sender{post: post, slots: slots, now: now, last: map[string]time.Time{}, clocks: map[string]*clock{}, flight: make(chan struct{}, InFlight), aside: make(chan struct{}, InFlight)}
}

// taken notes that the participant took a record, unless that was noted of late.
func (s *sender) taken(host string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.last[host]) >= TookInterval {
		s.last[host] = now
		s.lately = append(s.lately, host)
	}
}

// due returns the participants noted since it was last called.
func (s *sender) due() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	hosts := s.lately
	s.lately = nil
	return hosts
}

// acquire takes a slot of the participant: a shared one, or one of its own when the shared are not at hand.
func (s *sender) acquire(ctx context.Context, host string) (func(), error) {
	release, err := s.slots.Acquire(ctx, host, PerReceiver, SendTimeout+Margin)
	if err == nil || ctx.Err() != nil {
		return release, err
	}
	s.mu.Lock()
	if s.fallback == nil {
		s.fallback = map[string]chan struct{}{}
	}
	c := s.fallback[host]
	if c == nil {
		c = make(chan struct{}, 1)
		s.fallback[host] = c
	}
	s.mu.Unlock()
	select {
	case c <- struct{}{}:
		return func() { <-c }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// to sends the jobs to one participant until they are done, it fails as not well, or ctx ends. Jobs of one author
// go in their order; strict sends those of one partition in their order, to make no exceptions (ADR-0004 §5). It
// returns the failure that stopped it, with all the records that failed, nil when none did.
func (s *sender) to(ctx context.Context, flight chan struct{}, until func() time.Time, t Target, jobs []*job, b *bodies, wt *watch, strict bool) *Unwell {
	var chains [][]*job
	byKey := map[string]int{}
	for _, j := range jobs {
		key := j.rec.Actor
		if strict {
			key = strconv.Itoa(j.rec.Partition)
		}
		i, ok := byKey[key]
		if !ok {
			i = len(chains)
			byKey[key] = i
			chains = append(chains, nil)
		}
		chains[i] = append(chains[i], j)
	}
	queue := make(chan []*job, len(chains))
	for _, c := range chains {
		queue <- c
	}
	close(queue)
	var (
		mu      sync.Mutex
		fails   []*job
		asked   *Unwell   // to wait, by the participant
		through time.Time // when the last was done with
		wg      sync.WaitGroup
	)
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return asked != nil || len(fails) >= delivery.UnwellAfter
	}
	// did sorts a failure out: the chains are of different authors, so that one that goes through while another
	// fails tells that the record fails, and not the participant (ADR-0004 §5).
	did := func(j *job, u *Unwell, start time.Time) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case u != nil && u.RetryAfter > 0:
			asked = u
		case u != nil && through.After(start):
			j.alone = u
		case u != nil:
			j.failed = u
			fails = append(fails, j)
		case j.status != pending:
			through = time.Now()
			for _, f := range fails {
				f.alone, f.failed = f.failed, nil
			}
			fails = nil
		}
	}
	if wt != nil {
		longest := 0
		for _, c := range chains {
			longest = max(longest, len(c))
		}
		wt.turns.Store(int64(max(longest, (len(jobs)+PerReceiver-1)/PerReceiver)))
	}
	for range min(PerReceiver, len(chains)) {
		wg.Go(func() {
			for chain := range queue {
				for _, j := range chain {
					if j.status != pending {
						continue
					}
					if j.waits || stopped() || ctx.Err() != nil {
						break
					}
					start := time.Now()
					did(j, s.one(ctx, flight, until, t, j, b, wt), start)
					if j.status == pending {
						break // the author's next records wait for this one
					}
				}
			}
		})
	}
	wg.Wait()
	return together(asked, fails)
}

// together makes one failure of the participant of the records that failed: each of them counts, so that what tries
// the participant next takes one that has not failed. asked is what the participant asked for, if it did.
func together(asked *Unwell, fails []*job) *Unwell {
	if asked == nil && len(fails) == 0 {
		return nil
	}
	var u Unwell
	if asked != nil {
		u = *asked
	} else {
		u = *fails[0].failed
		u.Records = nil
	}
	for _, j := range fails {
		u.Records = append(u.Records, j.ref())
	}
	return &u
}

// one sends one job. A failure that tells the participant is not well is returned; the job stays pending then, and
// when ctx ended or the lease has too little time left.
func (s *sender) one(ctx context.Context, flight chan struct{}, until func() time.Time, t Target, j *job, b *bodies, wt *watch) *Unwell {
	if until().Sub(s.now()) < SendTimeout+Margin {
		return nil
	}
	c := s.clock(t.Host)
	c.move(0, 1, 0)
	release, err := s.acquire(ctx, t.Host)
	if err != nil {
		c.move(0, -1, 0)
		return nil
	}
	c.move(0, -1, 1)
	defer func() {
		release()
		c.move(0, 0, -1)
	}()
	if wt.gone() {
		flight = s.aside
	}
	select {
	case flight <- struct{}{}:
		defer wt.hold(func() { <-flight })()
	case <-ctx.Done():
		return nil
	}
	deadline := s.now().Add(SendTimeout)
	if end := until().Add(-Margin); end.Before(deadline) {
		deadline = end
	}
	sctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	c.move(1, 0, 0)
	defer c.move(-1, 0, 0)
	sctx = outbound.WithOwn(sctx, func(own bool) {
		if own {
			c.move(-1, 0, 0)
		} else {
			c.move(1, 0, 0)
		}
	})
	resp, err := s.post.Post(sctx, t.Inbox, b.of(j.rec, j.choice.Form))
	switch {
	case err != nil && errors.Is(err, outbound.ErrForbidden):
		j.status, j.response = refused, err.Error()
		return nil
	case err != nil && ctx.Err() != nil:
		return nil // stopped by the caller: sent again later
	case err != nil:
		return &Unwell{Reason: err.Error(), Records: []Ref{j.ref()}}
	}
	r := delivery.Classify(resp.Status, resp.RetryAfter(s.now()))
	switch r.Outcome {
	case delivery.Delivered:
		j.status = delivered
		s.taken(t.Host)
	case delivery.Refused:
		j.status, j.response = refused, r.Reason+": "+resp.Snippet()
	default:
		return &Unwell{Reason: "status " + strconv.Itoa(resp.Status), Status: resp.Status, RetryAfter: r.RetryAfter, Records: []Ref{j.ref()}}
	}
	return nil
}
