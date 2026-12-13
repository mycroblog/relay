// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Worker delivers the records of the log, one lease at a time (ADR-0004 §6).
type Worker struct {
	Store   Store
	Log     recordlog.Log
	Targets func(ctx context.Context) (Targets, error)
	Post    Poster
	Slots   limits.Slots
	Relay   delivery.Relay
	// Pause stops the delivery to a participant that refuses every new post (ADR-0004 §5).
	Pause func(ctx context.Context, host string) error
	// Retention is how long the log keeps records (ADR-0002 §8).
	Retention func(ctx context.Context) (time.Duration, error)
	Logger    *slog.Logger
	Metrics   *Metrics
	Now       func() time.Time

	once   sync.Once
	sender *sender
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) init() {
	w.once.Do(func() { w.sender = newSender(w.Post, w.Slots, w.now) })
}

// round is the delivery of one lease.
type round struct {
	w       *Worker
	lease   Lease
	state   State
	targets Targets
	bodies  *bodies
	// cutoff is the time before which records may have left the log for their age: a member that joined after it
	// lost none of them.
	cutoff time.Time
}

// Round delivers what a lease has to deliver, for up to RoundTime, and gives the lease back. stop tells it to take
// up no more batches: it finishes the one going, keeps its progress and returns (NFR-REL-6). It reports whether it
// moved anything.
func (w *Worker) Round(ctx context.Context, stop <-chan struct{}, l Lease) (moved bool, err error) {
	w.init()
	r := &round{w: w, lease: l, bodies: &bodies{relay: w.Relay}}
	defer func() {
		if rerr := w.Store.Release(context.WithoutCancel(ctx), r.lease); rerr != nil && !errors.Is(rerr, ErrLost) {
			err = errors.Join(err, rerr)
		}
	}()
	if r.state, err = w.Store.Load(ctx, l); err != nil {
		return false, err
	}
	if r.targets, err = w.Targets(ctx); err != nil {
		return false, err
	}
	retention, err := w.Retention(ctx)
	if err != nil {
		return false, err
	}
	start := w.now()
	r.cutoff = start.Add(-retention)
	if err := r.join(ctx); err != nil {
		return false, err
	}
	for w.now().Sub(start) < RoundTime {
		select {
		case <-stop:
			return moved, nil
		default:
		}
		grouped, err := r.group(ctx)
		if err != nil {
			return moved, err
		}
		detached, err := r.detached(ctx)
		if err != nil {
			return moved, err
		}
		if !grouped && !detached {
			return moved, nil
		}
		moved = true
	}
	return moved, nil
}

// join puts the members that are new to the lease's partitions in the group, from where their delivery started:
// a member whose start the group has passed is out of it from there, and catches up (behavior.md §6). The
// participants that the round sees may be late by a while; nothing that was taken after a member's start is lost
// for that.
func (r *round) join(ctx context.Context) error {
	var progress Progress
	for _, m := range r.targets.Members(r.lease.Group) {
		var parts []int
		for _, p := range r.lease.Partitions() {
			if since, ok := r.state.Joined[m.Host][p]; ok && sameTime(since, m.Since) {
				continue
			}
			parts = append(parts, p)
			start, err := r.w.Log.Before(ctx, p, m.Since)
			if err != nil {
				return err
			}
			if start < r.state.Positions[p] {
				detach(&progress, m.Host, p, start)
			}
		}
		if len(parts) > 0 {
			if progress.Joined == nil {
				progress.Joined = map[string]Join{}
			}
			progress.Joined[m.Host] = Join{Since: m.Since, Partitions: parts}
		}
	}
	if progress.Empty() {
		return nil
	}
	return r.commit(ctx, progress)
}

// sameTime reports whether two times are the same as a database keeps them: to the millisecond.
func sameTime(a, b time.Time) bool { return a.Sub(b).Abs() < time.Millisecond }

// perPartition is how many records of one partition a batch reads.
func (r *round) perPartition() int { return max(BatchSize/len(r.lease.Partitions()), 16) }

func (r *round) unwell(host string) bool {
	h, ok := r.state.Health[host]
	return ok && h.Failures > 0
}

func (r *round) detachedIn(host string, p int) bool {
	_, ok := r.state.Detached[host].Positions[p]
	return ok
}

// group delivers the next batch of the log to the group's members, and moves the group on. It reports whether
// there was something to read.
func (r *round) group(ctx context.Context) (bool, error) {
	members := r.targets.Members(r.lease.Group)
	records := map[int][]kernel.Record{}
	gaps := map[int]int64{}
	progress := Progress{Positions: map[int]int64{}}
	read := false
	for _, p := range r.lease.Partitions() {
		at := r.state.Positions[p]
		tail, err := r.w.Log.Tail(ctx, p)
		if err != nil {
			return false, err
		}
		if tail <= at {
			continue
		}
		read = true
		recs, err := r.w.Log.Read(ctx, p, at, r.perPartition())
		if err != nil {
			return false, err
		}
		records[p] = recs
		// Records that left the log before the group read them (ADR-0002 §8).
		next := tail
		if len(recs) > 0 {
			next = recs[0].Position - 1
			progress.Positions[p] = recs[len(recs)-1].Position
		} else {
			progress.Positions[p] = tail
		}
		if next > at {
			gaps[p] = next - at
		}
	}
	if !read {
		return false, nil
	}
	work := map[string][]*job{}
	for _, m := range members {
		out := !m.Sending || r.unwell(m.Host)
		for _, p := range r.lease.Partitions() {
			if r.detachedIn(m.Host, p) {
				continue
			}
			if gap := gaps[p]; gap > 0 && !m.Since.After(r.cutoff) {
				progress.GivenUp = append(progress.GivenUp, GivenUp{Host: m.Host, Reason: Expired, Count: gap})
			}
			if out {
				// Out of the group where it is behind: from the first record of the batch (ADR-0004 §4).
				detach(&progress, m.Host, p, r.state.Positions[p]+gaps[p])
				continue
			}
			for i := range records[p] {
				j := r.job(m, &records[p][i])
				work[m.Host] = append(work[m.Host], j)
			}
		}
	}
	failures := r.send(ctx, work, members)
	for host, js := range work {
		r.settle(&progress, host, js, failures[host], func(p int) int64 { return r.state.Positions[p] + gaps[p] }, false)
	}
	return true, r.commit(ctx, progress)
}

// job decides what a record is for a target.
func (r *round) job(t Target, rec *kernel.Record) *job {
	j := &job{rec: rec}
	if rec.Received.Before(t.Since) {
		j.status = skipped // taken before it joined (behavior.md §6)
		return j
	}
	j.choice = delivery.Choose(*rec, delivery.Receiver{Host: t.Host, Caps: t.Caps}, r.targets.Sender(rec.Sender))
	switch {
	case j.choice.Form == delivery.Skip:
		j.status = skipped
	case j.choice.Delayed:
		j.status = reserved
	}
	return j
}

// send runs the jobs, every participant at once. Once Majority of them are done, the rest get Grace before they
// are stopped and put out of the group (ADR-0004 §4).
func (r *round) send(ctx context.Context, work map[string][]*job, ts []Target) map[string]*Unwell {
	byHost := map[string]Target{}
	for _, t := range ts {
		byHost[t.Host] = t
	}
	type done struct {
		host string
		u    *Unwell
	}
	results := make(chan done, len(work))
	cancels := map[string]context.CancelFunc{}
	for host, js := range work {
		hctx, cancel := context.WithCancel(ctx)
		cancels[host] = cancel
		go func() {
			results <- done{host, r.w.sender.to(hctx, r.lease.Until, byHost[host], js, r.bodies, false)}
		}()
	}
	failures := map[string]*Unwell{}
	need := int(math.Ceil(delivery.Majority * float64(len(work))))
	var grace <-chan time.Time
	for n := 0; n < len(work); {
		select {
		case d := <-results:
			n++
			cancels[d.host]()
			delete(cancels, d.host)
			if d.u != nil {
				failures[d.host] = d.u
			}
			if n >= need && grace == nil && n < len(work) {
				grace = time.After(delivery.Grace)
			}
		case <-grace:
			for _, cancel := range cancels {
				cancel()
			}
		}
	}
	return failures
}

// settle puts what a participant's jobs did into the progress. from is where the participant stood in a partition
// before the jobs. Where a record is still to send, the participant is out of the group from there; the records
// after it that it has are its exceptions.
func (r *round) settle(progress *Progress, host string, js []*job, u *Unwell, from func(int) int64, outAlready bool) {
	byPartition := map[int][]*job{}
	for _, j := range js {
		byPartition[j.rec.Partition] = append(byPartition[j.rec.Partition], j)
		switch j.status {
		case refused:
			reason := Refused
			if j.stuck {
				reason = Stuck
			}
			progress.GivenUp = append(progress.GivenUp, GivenUp{Host: host, Reason: reason, Count: 1, Record: j.rec.ID,
				Activity: j.rec.Activity, Response: j.response})
			r.w.Metrics.sent(j.choice.Form, "refused")
		case delivered:
			r.w.Metrics.sent(j.choice.Form, "delivered")
		case reserved:
			progress.Reservations = append(progress.Reservations, Reservation{Host: host,
				Record: Ref{j.rec.Partition, j.rec.Position}, Form: j.choice.Form, At: j.rec.Received.Add(delivery.EditDelay)})
		}
	}
	r.tally(progress, host, js)
	if u != nil {
		if progress.Unwell == nil {
			progress.Unwell = map[string]Unwell{}
		}
		progress.Unwell[host] = *u
		r.w.Metrics.sent("", "unwell")
		r.w.Logger.Info("participant not well", "host", host, "reason", u.Reason)
	}
	for p, pjs := range byPartition {
		slices.SortFunc(pjs, func(a, b *job) int { return int(a.rec.Position - b.rec.Position) })
		first := slices.IndexFunc(pjs, func(j *job) bool { return j.status == pending })
		if first < 0 {
			if outAlready {
				detach(progress, host, p, pjs[len(pjs)-1].rec.Position)
			}
			continue
		}
		at := from(p)
		if first > 0 {
			at = pjs[first-1].rec.Position
		}
		detach(progress, host, p, at)
		for _, j := range pjs[first+1:] {
			if j.status.sent() {
				if progress.Exceptions == nil {
					progress.Exceptions = map[string][]Ref{}
				}
				progress.Exceptions[host] = append(progress.Exceptions[host], Ref{p, j.rec.Position})
			}
		}
	}
}

// tally counts the new posts that went to a participant, in the order they were taken. Only a refusal, or a post
// taken after refusals, is written: what goes well costs no write per participant (ADR-0004, the reasons).
func (r *round) tally(progress *Progress, host string, js []*job) {
	var creates []*job
	for _, j := range js {
		if j.rec.Kind == kernel.Create && (j.status == delivered || j.status == refused && !j.stuck) {
			creates = append(creates, j)
		}
	}
	if len(creates) == 0 {
		return
	}
	slices.SortFunc(creates, func(a, b *job) int { return a.rec.Received.Compare(b.rec.Received) })
	var t Tally
	for _, j := range creates {
		if j.status == delivered {
			t = Tally{Taken: true}
		} else {
			t.Refused++
		}
	}
	if t.Refused == 0 && r.state.Refusals[host] == 0 {
		return
	}
	if progress.Tallies == nil {
		progress.Tallies = map[string]Tally{}
	}
	progress.Tallies[host] = t
}

func detach(progress *Progress, host string, p int, at int64) {
	if progress.Detached == nil {
		progress.Detached = map[string]map[int]int64{}
	}
	if progress.Detached[host] == nil {
		progress.Detached[host] = map[int]int64{}
	}
	progress.Detached[host][p] = at
}

// commit keeps the progress, and pauses the participants that refuse every new post.
func (r *round) commit(ctx context.Context, p Progress) error {
	l, refusals, err := r.w.Store.Commit(context.WithoutCancel(ctx), r.lease, p, LeaseHold)
	if err != nil {
		return err
	}
	r.lease = l
	r.state.apply(p, r.w.now())
	for _, g := range p.GivenUp {
		r.w.Metrics.givenUp(g.Reason, g.Count)
	}
	if r.state.Refusals == nil {
		r.state.Refusals = map[string]int{}
	}
	for host, n := range refusals {
		r.state.Refusals[host] = n
		if n < delivery.RefusalsToPause {
			continue
		}
		r.w.Logger.Warn("delivery paused: every new post is refused", "host", host, "refused", n)
		if err := r.w.Pause(ctx, host); err != nil {
			r.w.Logger.Error("pausing the delivery", "host", host, "error", err)
		}
	}
	return nil
}

// apply brings the state up to date with a progress that was kept.
func (s *State) apply(p Progress, now time.Time) {
	if s.Positions == nil {
		s.Positions = map[int]int64{}
	}
	for part, at := range p.Positions {
		s.Positions[part] = at
	}
	if s.Detached == nil {
		s.Detached = map[string]Detached{}
	}
	if s.Joined == nil {
		s.Joined = map[string]map[int]time.Time{}
	}
	for host, j := range p.Joined {
		if s.Joined[host] == nil {
			s.Joined[host] = map[int]time.Time{}
		}
		d, out := s.Detached[host]
		for _, part := range j.Partitions {
			s.Joined[host][part] = j.Since
			if out {
				delete(d.Positions, part)
				for ref := range d.Exceptions {
					if ref.Partition == part {
						delete(d.Exceptions, ref)
					}
				}
			}
		}
		if out && len(d.Positions) == 0 {
			delete(s.Detached, host)
		}
	}
	for host, parts := range p.Detached {
		d, ok := s.Detached[host]
		if !ok {
			d = Detached{Positions: map[int]int64{}, Exceptions: map[Ref]struct{}{}}
			s.Detached[host] = d
		}
		for part, at := range parts {
			d.Positions[part] = at
		}
	}
	for host, refs := range p.Exceptions {
		for _, ref := range refs {
			s.Detached[host].Exceptions[ref] = struct{}{}
		}
	}
	for _, d := range s.Detached {
		for ref := range d.Exceptions {
			if at, ok := d.Positions[ref.Partition]; !ok || ref.Position <= at {
				delete(d.Exceptions, ref)
			}
		}
	}
	for host, parts := range p.Rejoined {
		d := s.Detached[host]
		for _, part := range parts {
			delete(d.Positions, part)
			for ref := range d.Exceptions {
				if ref.Partition == part {
					delete(d.Exceptions, ref)
				}
			}
		}
		if len(d.Positions) == 0 {
			delete(s.Detached, host)
		}
	}
	if s.Health == nil {
		s.Health = map[string]Health{}
	}
	for host, u := range p.Unwell {
		h := s.Health[host]
		h.Failures++
		h.Reason = u.Reason
		h.NextTry = now.Add(delivery.Backoff(h.Failures, u.RetryAfter))
		if h.Stuck == u.Stuck {
			h.StuckTries++
		} else {
			h.Stuck, h.StuckTries = u.Stuck, 1
		}
		s.Health[host] = h
	}
}
