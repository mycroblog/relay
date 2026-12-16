// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/app/attribute"
	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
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
	// Condition returns the relay's condition, normalized (FR-231).
	Condition func(ctx context.Context) (filter.Condition, error)
	// Attributes read how far the attributes of the posts were filled, and their history (ADR-0008 §4).
	Attributes Attributes
	Logger     *slog.Logger
	Metrics    *Metrics
	Now        func() time.Time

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

// took keeps which participants took a record of late, all at once: a write for each would add up with their number. A
// failure only leaves the operator with an older time.
func (w *Worker) took(ctx context.Context) {
	hosts := w.sender.due()
	if len(hosts) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StopGrace)
	defer cancel()
	if err := w.Store.Took(ctx, hosts); err != nil {
		w.Logger.WarnContext(ctx, "keeping when participants last took a record", "participants", len(hosts), "error", err)
	}
}

// Attributes read the history of the posts' attributes.
type Attributes interface {
	Filled(ctx context.Context) (map[int]int64, error)
	History(ctx context.Context, objects []string) (map[string][]attribute.Entry, error)
}

// round is the delivery of one lease. The group goes on in the goroutine of Round, and each participant that is out of
// the group in a lane of its own beside it, so that none waits for another (NFR-REL-3).
type round struct {
	w       *Worker
	targets Targets
	// relay is the relay's condition; filtered tells that a condition applies to what the lease delivers, so that
	// it waits for the attributes and reads them (ADR-0008 §4).
	relay    filter.Condition
	filtered bool
	// held are the partitions where a member that came from another group waits until that group delivered what
	// was taken before it came, so that an author's records keep their order; by host and partition, the last
	// position taken before it came (ADR-0004 §1).
	held map[string]map[int]int64
	// cutoff is the time before which records may have left the log for their age: a member that joined after it
	// lost none of them.
	cutoff time.Time
	end    time.Time // when it takes up no more than it has to
	stop   <-chan struct{}
	turn   int // the partition that the next batch begins with

	// sending ends what is being sent: a while after stop, and when the lease is lost.
	sending context.Context
	abort   context.CancelFunc

	lease Lease // as it was taken: expires tells until when it holds

	mu      sync.Mutex // guards what follows, and the commits
	expires time.Time
	state   State
	// reach is where the group will be, by partition, once the batch that is being sent is done. A participant is
	// back in the group only from there: one put back below it would miss the rest of the batch.
	reach   map[int]int64
	lanes   map[string]bool // the participants whose lanes run
	left    map[string]bool // those that the group did not wait for, while what was sent to them is on the way
	running sync.WaitGroup  // of both
	moved   bool
	err     error         // what ended a lane
	nudge   chan struct{} // a lane ended

	// yield gives the worker's slot to another lease while the group has nothing, and resume takes one again.
	yield, resume func()
	yielded       bool
}

// Round delivers what a lease has to deliver, for up to RoundTime, and gives the lease back. stop tells it to take
// up no more batches: it finishes the one going, keeps its progress and returns (NFR-REL-6). It reports whether it
// moved anything.
func (w *Worker) Round(ctx context.Context, stop <-chan struct{}, l Lease) (bool, error) {
	return w.round(ctx, stop, l, func() {}, func() {})
}

func (w *Worker) round(ctx context.Context, stop <-chan struct{}, l Lease, yield, resume func()) (moved bool, err error) {
	w.init()
	r := &round{w: w, lease: l, expires: l.Until, stop: stop, lanes: map[string]bool{}, left: map[string]bool{}, nudge: make(chan struct{}, 1), yield: yield, resume: resume}
	defer func() {
		w.took(ctx)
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
	if r.relay, err = w.Condition(ctx); err != nil {
		return false, err
	}
	r.filtered = !r.relay.Empty()
	for _, t := range r.targets.Serving(l.Group) {
		r.filtered = r.filtered || t.Conditioned()
	}
	start := w.now()
	r.cutoff, r.end = start.Add(-retention), start.Add(RoundTime)
	if err := r.join(ctx); err != nil {
		return false, err
	}
	if err := r.hold(ctx); err != nil {
		return false, err
	}
	r.reach = map[int]int64{}
	for _, p := range l.Partitions() {
		r.reach[p] = r.state.Positions[p]
	}
	return r.run(ctx)
}

// run goes on with the group and the lanes until neither has anything left, or the round is over.
func (r *round) run(ctx context.Context) (bool, error) {
	r.sending, r.abort = context.WithCancel(ctx)
	defer r.abort()
	over := make(chan struct{})
	var keeping sync.WaitGroup
	keeping.Go(func() { r.keep(over) })
	defer keeping.Wait()
	defer close(over)
	defer r.running.Wait()

	idle := time.NewTicker(RoundIdle)
	defer idle.Stop()
	for {
		news := r.w.sender.listen()
		running := r.start()
		var grouped bool
		var err error
		if !r.stopped() && (running || r.w.now().Before(r.end)) {
			grouped, err = r.group(ctx)
		}
		r.mu.Lock()
		r.moved = r.moved || grouped
		if err == nil {
			err = r.err
		}
		moved := r.moved
		running = r.waits()
		r.mu.Unlock()
		switch {
		case err != nil:
			r.abort()
			return moved, err
		case grouped:
			continue
		case !running:
			return moved, nil
		}
		// The lanes hold the lease: the group is looked at again until they are done.
		if !r.yielded {
			r.yielded = true
			r.yield()
		}
		select {
		case <-r.nudge:
		case <-news:
		case <-idle.C:
		}
	}
}

func (r *round) stopped() bool {
	select {
	case <-r.stop:
		return true
	default:
		return false
	}
}

// working takes a slot of the worker again when it was given away.
func (r *round) working() {
	if r.yielded {
		r.resume()
		r.yielded = false
	}
}

// keep holds the lease while the round goes on, whatever it waits for, and ends what is being sent a while after the
// process was told to stop.
func (r *round) keep(over <-chan struct{}) {
	t := time.NewTicker(LeaseHold / 3)
	defer t.Stop()
	stop := r.stop
	var cut <-chan time.Time
	for {
		select {
		case <-over:
			return
		case <-stop:
			stop = nil
			cut = time.After(StopGrace)
		case <-cut:
			r.abort()
		case <-t.C:
			r.mu.Lock()
			if err := r.commit(r.sending, Progress{}); err != nil {
				r.fail(err)
			}
			r.mu.Unlock()
		}
	}
}

// fail ends the round for an error. The caller holds mu.
func (r *round) fail(err error) {
	if r.err == nil {
		r.err = err
	}
	r.abort()
}

// holds tells until when the lease holds.
func (r *round) holds() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.expires
}

// waits tells whether something is being sent beside the group. The caller holds mu.
func (r *round) waits() bool { return len(r.lanes)+len(r.left) > 0 }

// start starts the lanes of the participants out of the group that can be sent to and have none, unless the round is
// over, and reports whether any runs.
func (r *round) start() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.w.now()
	// Past the end, those that are well are still sent to while a participant that is not holds the round up.
	over := !now.Before(r.end)
	if r.stopped() || over && !r.waits() || r.err != nil {
		return r.waits()
	}
	for host := range r.state.Detached {
		t, ok := r.targets[host]
		if !ok || !t.Member() || t.Group() != r.lease.Group || !t.Sending || r.lanes[host] || r.left[host] {
			continue // paused, waiting for its Accept, in another group, or gone: the patrol forgets those
		}
		if h := r.state.Health[host]; h.Failures > 0 && (over || h.NextTry.After(now)) {
			continue
		}
		r.lanes[host] = true
		r.running.Go(func() { r.lane(t) })
	}
	return r.waits()
}

// join puts the members that are new to the lease's partitions in the group, from where their delivery started:
// a member whose start the group has passed is out of it from there, and catches up (behavior.md §6). The
// participants that the round sees may be late by a while; nothing that was taken after a member's start is lost
// for that.
func (r *round) join(ctx context.Context) error {
	var progress Progress
	for _, m := range r.targets.Members(r.lease.Group) {
		joined := m.Joined()
		moved := !joined.Equal(m.Since) // from another group: what it is behind on there, it keeps
		var parts []int
		for _, p := range r.lease.Partitions() {
			if since, ok := r.state.Joined[m.Host][p]; ok && sameTime(since, joined) {
				continue
			}
			parts = append(parts, p)
			if moved && r.detachedIn(m.Host, p) {
				continue
			}
			start, err := r.w.Log.Before(ctx, p, joined)
			if err != nil {
				return err
			}
			if start < r.state.Positions[p] {
				fall(&progress, m.Host, p, start)
			}
		}
		if len(parts) > 0 {
			if progress.Joined == nil {
				progress.Joined = map[string]Join{}
			}
			progress.Joined[m.Host] = Join{Since: joined, Partitions: parts, Keep: moved}
		}
	}
	if progress.Empty() {
		return nil
	}
	return r.commit(ctx, progress)
}

// until returns how far the group may go in a partition while a member waits for the group it came from.
func (r *round) until(p int) (int64, bool) {
	var until int64
	found := false
	for host, parts := range r.held {
		before, ok := parts[p]
		if !ok || r.detachedIn(host, p) {
			continue
		}
		if !found || before < until {
			until, found = before, true
		}
	}
	return until, found
}

// hold finds the members that came from another group that has not delivered yet what was taken before they
// came.
func (r *round) hold(ctx context.Context) error {
	r.held = map[string]map[int]int64{}
	var positions map[[2]int]int64
	for _, m := range r.targets.Members(r.lease.Group) {
		ms := m.moves()
		if len(ms) == 0 {
			continue
		}
		last := ms[len(ms)-1]
		left := delivery.GroupOf(m.Host, !last.Conditioned)
		if positions == nil {
			ov, err := r.w.Store.Overview(ctx)
			if err != nil {
				return err
			}
			positions = ov.Positions
		}
		for _, p := range r.lease.Partitions() {
			before, err := r.w.Log.Before(ctx, p, last.At)
			if err != nil {
				return err
			}
			if positions[[2]int{left, p}] < before {
				if r.held[m.Host] == nil {
					r.held[m.Host] = map[int]int64{}
				}
				r.held[m.Host][p] = before
			}
		}
	}
	return nil
}

// sameTime reports whether two times are the same as a database keeps them: to the millisecond.
func sameTime(a, b time.Time) bool { return a.Sub(b).Abs() < time.Millisecond }

// perPartition is how many records of one partition a batch reads.
func (r *round) perPartition() int { return max(BatchSize/len(r.lease.Partitions()), 16) }

// take is how many records a batch of the group reads, so that a large group is done with it in a while: it is cut
// short to no more than about BatchSends sends.
func (r *round) take(members int) int { return max(1, min(BatchSize, BatchSends/max(members, 1))) }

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
	members := r.targets.Serving(r.lease.Group)
	facts := map[string]delivery.Facts{}
	left := r.take(len(members))
	records := map[int][]kernel.Record{}
	gaps := map[int]int64{}
	progress := Progress{Positions: map[int]int64{}}
	read := false
	var filled map[int]int64
	if r.filtered {
		var err error
		if filled, err = r.w.Attributes.Filled(ctx); err != nil {
			return false, err
		}
	}
	tails, err := r.w.Log.Tails(ctx)
	if err != nil {
		return false, err
	}
	parts := r.lease.Partitions()
	for i := range parts {
		p := parts[(r.turn+i)%len(parts)]
		at := r.state.Positions[p] // only this goroutine moves them
		tail := tails[p]
		if tail <= at || left <= 0 {
			continue
		}
		r.working()
		recs, err := r.w.Log.Read(ctx, p, at, min(r.perPartition(), left))
		if err != nil {
			return false, err
		}
		if r.filtered {
			ready := r.ready(recs, filled[p])
			if len(ready) == 0 && len(recs) > 0 {
				continue // waiting for the attributes
			}
			recs = ready
		}
		r.mu.Lock()
		until, waits := r.until(p)
		r.mu.Unlock()
		if waits {
			// A member came from a group that is not through what was taken before: the group waits for it there.
			ready := recs[:0:0]
			for _, rec := range recs {
				if rec.Position > until {
					break
				}
				ready = append(ready, rec)
			}
			if len(ready) == 0 && (len(recs) > 0 || tail > until && at >= until) {
				continue
			}
			recs = ready
		}
		read = true
		records[p] = recs
		left -= len(recs)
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
	r.turn++
	if err := r.readFacts(ctx, records, facts); err != nil {
		return false, err
	}
	work := map[string][]*job{}
	r.mu.Lock()
	for p, at := range progress.Positions {
		r.reach[p] = at
	}
	for _, m := range members {
		out := !m.Sending || r.unwell(m.Host)
		current := m.Group() == r.lease.Group
		for _, p := range r.lease.Partitions() {
			if r.detachedIn(m.Host, p) {
				continue
			}
			if gap := gaps[p]; gap > 0 && current && !m.Since.After(r.cutoff) {
				progress.GivenUp = append(progress.GivenUp, GivenUp{Host: m.Host, Reason: Expired, Count: gap})
			}
			if out {
				// Out of the group where it is behind: from the first record of the batch (ADR-0004 §4).
				fall(&progress, m.Host, p, r.state.Positions[p]+gaps[p])
				continue
			}

			for i := range records[p] {
				j := r.job(m, &records[p][i], facts)
				if m.GroupAt(records[p][i].Received) != r.lease.Group {
					j.status = skipped // the other group it was in delivers it (ADR-0004 §1)
				}
				work[m.Host] = append(work[m.Host], j)
			}
		}
	}
	r.mu.Unlock()
	attempts := r.send(work, members)
	r.mu.Lock()
	defer r.mu.Unlock()
	late := map[string]*attempt{}
	for host, a := range attempts {
		select {
		case <-a.ended:
			r.settle(&progress, host, a.jobs, a.unwell, func(p int) int64 { return r.state.Positions[p] + gaps[p] }, false, true)
		default:
			late[host] = a
			r.leave(&progress, host, a, gaps)
		}
	}
	if err := r.commit(ctx, progress); err != nil {
		return true, err
	}
	for host, a := range late {
		r.left[host] = true
		r.running.Go(func() { r.finish(host, a) })
	}
	return true, nil
}

// job decides what a record is for a target.
func (r *round) job(t Target, rec *kernel.Record, facts map[string]delivery.Facts) *job {
	j := &job{rec: rec}
	if rec.Received.Before(t.Since) {
		j.status = skipped // taken before it joined (behavior.md §6)
		return j
	}
	if r.filtered {
		f := facts[rec.ID]
		if !delivery.Admits(r.relay, rec.Kind, f) || !delivery.Admits(t.Condition, rec.Kind, f) {
			j.status = skipped // outside the conditions (ADR-0008)
			return j
		}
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

// attempt is the sending of a batch to a participant.
type attempt struct {
	jobs  []*job
	watch *watch
	ended chan struct{}
	// unwell is there once ended is closed.
	unwell *Unwell
}

// send runs the jobs, every participant at once. Once some are done, it does not wait for those that keep the relay
// waiting for much longer than they did (ADR-0004 §4): what is being sent to these goes on. What it waited
// for in this process does not count against a participant.
func (r *round) send(work map[string][]*job, ts []Target) map[string]*attempt {
	byHost := map[string]Target{}
	for _, t := range ts {
		byHost[t.Host] = t
	}
	b := &bodies{relay: r.w.Relay}
	ended := make(chan string, len(work))
	attempts := map[string]*attempt{}
	waiting := map[string]*attempt{}
	for host, js := range work {
		a := &attempt{jobs: js, watch: r.w.sender.watch(host), ended: make(chan struct{})}
		attempts[host], waiting[host] = a, a
		go func() {
			a.unwell = r.w.sender.to(r.sending, r.w.sender.flight, r.holds, byHost[host], js, b, a.watch, false)
			close(a.ended)
			ended <- host
		}()
	}
	var took []time.Duration
	look := time.NewTicker(delivery.Grace / 8)
	defer look.Stop()
	for len(waiting) > 0 {
		select {
		case host := <-ended:
			if a := waiting[host]; a != nil && a.unwell == nil {
				took = append(took, a.watch.total())
			}
			delete(waiting, host)
		case <-look.C:
			var typical time.Duration
			if len(took) > 0 {
				slices.Sort(took)
				typical = took[len(took)/2]
			}
			for host, a := range waiting {
				late := delivery.Late(typical)
				if len(took) == 0 {
					// Nobody tells what is typical. They may all hang, and those out of the group must not wait.
					late = delivery.Alone(int(a.watch.turns.Load()))
				}
				if a.watch.total() > late {
					a.watch.leave()
					delete(waiting, host)
				}
			}
		}
	}
	return attempts
}

// leave puts a participant that the group does not wait for out of the group, in all of the lease's partitions: the
// caller commits it, and then finishes the attempt. The caller holds mu.
func (r *round) leave(progress *Progress, host string, a *attempt, gaps map[int]int64) {
	parts := map[int]bool{}
	for _, j := range a.jobs {
		parts[j.rec.Partition] = true
	}
	d := r.state.Detached[host]
	for _, p := range r.lease.Partitions() {
		if _, out := d.Positions[p]; out {
			continue
		}
		at := r.state.Positions[p]
		if parts[p] {
			at += gaps[p]
		} else if next, ok := progress.Positions[p]; ok {
			at = next
		}
		fall(progress, host, p, at)
	}
}

// finish keeps what came of an attempt that the group did not wait for.
func (r *round) finish(host string, a *attempt) {
	<-a.ended
	r.mu.Lock()
	defer r.mu.Unlock()
	starts := map[int]int64{}
	for _, j := range a.jobs {
		p := j.rec.Partition
		starts[p] = r.state.Detached[host].Positions[p]
	}
	progress := Progress{}
	r.settle(&progress, host, a.jobs, a.unwell, func(p int) int64 { return starts[p] }, true, false)
	r.rejoin(&progress, host, starts, starts)
	delete(r.left, host)
	if !progress.Empty() && r.err == nil {
		if err := r.commit(r.sending, progress); err != nil {
			r.fail(err)
		}
	}
	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// settle puts what a participant's jobs did into the progress. from is where the participant stood in a partition
// before the jobs. Where a record is still to send, the participant is out of the group from there; the records
// after it that it has are its exceptions.
func (r *round) settle(progress *Progress, host string, js []*job, u *Unwell, from func(int) int64, outAlready, falls bool) {
	out := detach
	if falls {
		out = fall
	}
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
		case pending:
			if j.alone == nil {
				break
			}
			if progress.Failed == nil {
				progress.Failed = map[string][]Ref{}
			}
			progress.Failed[host] = append(progress.Failed[host], j.ref())
			r.w.Metrics.sent(j.choice.Form, "failed")
			r.w.Logger.Info("record failed while others went through", "host", host, "record", j.rec.ID, "reason", j.alone.Reason)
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
				out(progress, host, p, pjs[len(pjs)-1].rec.Position)
			}
			continue
		}
		at := from(p)
		if first > 0 {
			at = pjs[first-1].rec.Position
		}
		out(progress, host, p, at)
		for _, j := range pjs[first+1:] {
			if j.status.sent() && j.status != already {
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

// fall puts a participant out of the group where it fell behind; where it is out already, the lower position stays.
func fall(progress *Progress, host string, p int, at int64) {
	if progress.Fallen == nil {
		progress.Fallen = map[string]map[int]int64{}
	}
	if progress.Fallen[host] == nil {
		progress.Fallen[host] = map[int]int64{}
	}
	if was, ok := progress.Fallen[host][p]; !ok || at < was {
		progress.Fallen[host][p] = at
	}
}

// ready returns the records of a partition that may go now: those whose attributes were filled, and those that
// waited for them long enough to go as not known (ADR-0008 §4). Records keep their order: it stops at the first
// that waits.
func (r *round) ready(recs []kernel.Record, filled int64) []kernel.Record {
	now := r.w.now()
	for i, rec := range recs {
		if rec.Position > filled && now.Sub(rec.Received) < delivery.AttributeWait {
			return recs[:i]
		}
	}
	return recs
}

// readFacts puts what the history says of the records that a condition applies to into facts, by the record's id.
func (r *round) readFacts(ctx context.Context, records map[int][]kernel.Record, facts map[string]delivery.Facts) error {
	if !r.filtered {
		return nil
	}
	var objects []string
	for _, recs := range records {
		for _, rec := range recs {
			if delivery.Filtered(rec.Kind) {
				objects = append(objects, rec.Object)
			}
		}
	}
	if len(objects) == 0 {
		return nil
	}
	slices.Sort(objects)
	h, err := r.w.Attributes.History(ctx, slices.Compact(objects))
	if err != nil {
		return err
	}
	for _, recs := range records {
		for _, rec := range recs {
			if delivery.Filtered(rec.Kind) {
				facts[rec.ID] = attribute.Facts(rec, h[rec.Object])
			}
		}
	}
	return nil
}

// commit keeps the progress, and pauses the participants that refuse every new post. The caller holds mu.
func (r *round) commit(ctx context.Context, p Progress) error {
	l, refusals, err := r.w.Store.Commit(context.WithoutCancel(ctx), r.lease, p, LeaseHold)
	if err != nil {
		return err
	}
	r.expires = l.Until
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
			if out && !j.Keep {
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
	for host, parts := range p.Fallen {
		d, ok := s.Detached[host]
		if !ok {
			d = Detached{Positions: map[int]int64{}, Exceptions: map[Ref]struct{}{}}
			s.Detached[host] = d
		}
		for part, at := range parts {
			if was, ok := d.Positions[part]; !ok || at < was {
				d.Positions[part] = at
			}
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
	for host, refs := range p.Failed {
		h := s.Health[host]
		if h.Failing == nil {
			h.Failing = map[Ref]Fail{}
		}
		for _, ref := range refs {
			f := h.Failing[ref]
			f.Tries, f.OthersThrough = f.Tries+1, true
			f.NextTry = now.Add(delivery.Backoff(f.Tries, 0))
			h.Failing[ref] = f
		}
		s.Health[host] = h
	}
	for host, u := range p.Unwell {
		h := s.Health[host]
		h.Failures++
		h.Reason = u.Reason
		h.NextTry = now.Add(delivery.Backoff(h.Failures, u.RetryAfter))
		if h.Failing == nil {
			h.Failing = map[Ref]Fail{}
		}
		for _, ref := range u.Records {
			f := h.Failing[ref]
			f.Tries++
			h.Failing[ref] = f
		}
		s.Health[host] = h
	}
}
