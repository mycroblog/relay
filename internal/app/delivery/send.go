// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// The pace of the delivery. Provisional until phase 9 (project/plan/implementation.md).
const (
	// SendTimeout bounds one send: the client's time limit, again for the other scheme of signatures, and again for
	// the other key while the relay changes keys.
	SendTimeout = 100 * time.Second
	// Margin is kept between the end of a send and the end of the lease (ADR-0004 §2).
	Margin = 10 * time.Second
	// LeaseHold is how long a lease lasts from its last commit.
	LeaseHold = 3 * time.Minute
	// RoundTime is how long a worker keeps a lease before it gives it back (ADR-0004 §6).
	RoundTime = time.Minute
	// BatchSize is how many records of the log a batch reads.
	BatchSize = 256
	// PerReceiver is how many records go to one participant at once, across the processes (ADR-0004 §3).
	PerReceiver = 8
	// InFlight is how many sends a process has going at once.
	InFlight = 256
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
	response string // of a refusal
	stuck    bool   // given up as it kept failing while another author's record went through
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
	flight chan struct{}

	took func(ctx context.Context, host string) // told at most once in TookInterval per participant

	mu       sync.Mutex
	last     map[string]time.Time     // when took was told of each participant
	fallback map[string]chan struct{} // the lower limit when the shared slots are not at hand (ADR-0004 §3)
}

func newSender(post Poster, slots limits.Slots, now func() time.Time, took func(context.Context, string)) *sender {
	return &sender{post: post, slots: slots, now: now, took: took, last: map[string]time.Time{}, flight: make(chan struct{}, InFlight)}
}

// taken tells that the participant took a record, unless it was told of late.
func (s *sender) taken(ctx context.Context, host string) {
	now := s.now()
	s.mu.Lock()
	due := now.Sub(s.last[host]) >= TookInterval
	if due {
		s.last[host] = now
	}
	s.mu.Unlock()
	if due {
		s.took(ctx, host)
	}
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
// returns the failure that stopped it, nil when none did.
func (s *sender) to(ctx context.Context, until time.Time, t Target, jobs []*job, b *bodies, strict bool) *Unwell {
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
		mu     sync.Mutex
		failed *Unwell
		wg     sync.WaitGroup
	)
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return failed != nil
	}
	for range min(PerReceiver, len(chains)) {
		wg.Go(func() {
			for chain := range queue {
				for _, j := range chain {
					if j.status != pending {
						continue
					}
					if stopped() || ctx.Err() != nil {
						break
					}
					if u := s.one(ctx, until, t, j, b); u != nil {
						mu.Lock()
						if failed == nil {
							failed = u
						}
						mu.Unlock()
					}
					if j.status == pending {
						break // the author's next records wait for this one
					}
				}
			}
		})
	}
	wg.Wait()
	return failed
}

// one sends one job. A failure that tells the participant is not well is returned; the job stays pending then, and
// when ctx ended or the lease has too little time left.
func (s *sender) one(ctx context.Context, until time.Time, t Target, j *job, b *bodies) *Unwell {
	if until.Sub(s.now()) < SendTimeout+Margin {
		return nil
	}
	release, err := s.acquire(ctx, t.Host)
	if err != nil {
		return nil
	}
	defer release()
	select {
	case s.flight <- struct{}{}:
		defer func() { <-s.flight }()
	case <-ctx.Done():
		return nil
	}
	deadline := s.now().Add(SendTimeout)
	if end := until.Add(-Margin); end.Before(deadline) {
		deadline = end
	}
	sctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	resp, err := s.post.Post(sctx, t.Inbox, b.of(j.rec, j.choice.Form))
	switch {
	case err != nil && errors.Is(err, outbound.ErrForbidden):
		j.status, j.response = refused, err.Error()
		return nil
	case err != nil && ctx.Err() != nil:
		return nil // stopped by the caller: sent again later
	case err != nil:
		return &Unwell{Reason: err.Error(), Stuck: Ref{j.rec.Partition, j.rec.Position}}
	}
	r := delivery.Classify(resp.Status, resp.RetryAfter(s.now()))
	switch r.Outcome {
	case delivery.Delivered:
		j.status = delivered
		s.taken(ctx, t.Host)
	case delivery.Refused:
		j.status, j.response = refused, r.Reason+": "+resp.Snippet()
	default:
		return &Unwell{Reason: "status " + strconv.Itoa(resp.Status), RetryAfter: r.RetryAfter, Stuck: Ref{j.rec.Partition, j.rec.Position}}
	}
	return nil
}
