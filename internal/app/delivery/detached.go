// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// lane delivers to a participant that is out of the group, from its own positions up to the group's, and puts it back
// where it caught up (ADR-0004 §4). One that is not well gets one record when its time has come; if that goes
// through, the rest follow. It ends when there is nothing more to do for now, or the round is over.
func (r *round) lane(t Target) {
	var err error
	for again := true; again && err == nil && !r.stopped() && r.sending.Err() == nil; {
		again, err = r.step(t)
		again = again && r.w.now().Before(r.end)
	}
	r.mu.Lock()
	delete(r.lanes, t.Host)
	if err != nil {
		r.fail(err)
	}
	r.mu.Unlock()
	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// step sends a participant that is out of the group its next batch. It reports whether to go on with it at once.
func (r *round) step(t Target) (bool, error) {
	ctx, host := r.sending, t.Host
	r.mu.Lock()
	if r.left[host] {
		r.mu.Unlock()
		return false, nil // what the group sent it is on the way: the rest comes after
	}
	d := r.state.Detached[host]
	positions, exceptions := maps.Clone(d.Positions), maps.Clone(d.Exceptions)
	reach := maps.Clone(r.reach)
	probe := r.unwell(host)
	failing := maps.Clone(r.state.Health[host].Failing)
	next := r.state.Health[host].NextTry
	due := !next.After(r.w.now())
	r.mu.Unlock()
	if probe && !due {
		return false, nil
	}
	progress := Progress{}
	facts := map[string]delivery.Facts{}
	starts := map[int]int64{}
	skipped := map[int]int{} // what it has already does not use up the batch
	for ref := range exceptions {
		skipped[ref.Partition]++
	}
	var js []*job
	for _, p := range slices.Sorted(maps.Keys(positions)) {
		if _, ok := r.held[host][p]; ok {
			continue // the group it came from is not through what was taken before it came
		}
		at, group := positions[p], reach[p]
		starts[p] = at
		if at >= group {
			continue
		}
		recs, err := r.w.Log.Read(ctx, p, at, int(min(int64(r.perPartition()+skipped[p]), group-at)))
		if err != nil {
			return false, err
		}
		if err := r.readFacts(ctx, map[int][]kernel.Record{p: recs}, facts); err != nil {
			return false, err
		}
		next := group
		if len(recs) > 0 {
			next = min(recs[0].Position-1, group)
		}
		if next > at { // records that left the log before it had them (ADR-0002 §8)
			lost := next - at
			for ref := range exceptions {
				if ref.Partition == p && ref.Position > at && ref.Position <= next {
					lost--
				}
			}
			if lost > 0 {
				progress.GivenUp = append(progress.GivenUp, GivenUp{Host: host, Reason: Expired, Count: lost})
			}
			detach(&progress, host, p, next)
		}
		starts[p] = next
		for i := range recs {
			if recs[i].Position > group {
				break
			}
			j := r.job(t, &recs[i], facts)
			if _, ok := exceptions[Ref{p, recs[i].Position}]; ok {
				j.status = already
			}
			j.waits = failing[j.ref()].NextTry.After(r.w.now())
			js = append(js, j)
		}
	}
	strict := len(exceptions) >= delivery.MaxExceptions
	var failure *Unwell
	if !probe {
		if len(js) > 0 {
			failure = r.catchUp(ctx, t, js, nil, strict)
		}
	} else {
		first, telling, far, err := r.toProbe(ctx, t, js, failing, exceptions, reach)
		if err != nil {
			return false, err
		}
		send := js
		if far {
			// Alone, as what lies between was not looked at; what it passes keeps its place.
			send, js = []*job{first}, append(js, first)
		}
		waited := r.w.now().Sub(next)
		switch {
		case !slices.ContainsFunc(js, func(j *job) bool { return j.status == pending }): // it moves on over what it has
		case !telling && waited < delivery.MinBackoff:
			return false, nil // another lease may have a record that tells more
		case first != nil:
			if claimed, err := r.w.Store.Probe(ctx, host, SendTimeout+Margin); err != nil || !claimed {
				return false, err
			}
			failure = r.catchUp(ctx, t, send, first, strict)
		case !doubtful(failing) || waited >= time.Minute:
			failure = r.retry(ctx, t, js, failing)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.settle(&progress, host, js, failure, func(p int) int64 { return starts[p] }, true, false)
	r.rejoin(&progress, host, starts, positions)
	if progress.Empty() {
		return false, nil
	}
	r.moved = true
	if err := r.commit(ctx, progress); err != nil {
		return false, err
	}
	_, out := r.state.Detached[host]
	return out && !r.unwell(host), nil
}

// rejoin puts a participant back in the group where it caught up with what the group is at by now, or will be once its
// batch is done. starts are where it stands but for progress, and was the positions that are kept: those that did not
// move need no writing. The caller holds mu.
func (r *round) rejoin(progress *Progress, host string, starts, was map[int]int64) {
	for p, at := range starts {
		if now, ok := progress.Detached[host][p]; ok {
			at = now
		}
		switch {
		case at >= r.reach[p]:
			delete(progress.Detached[host], p)
			rejoin(progress, host, p)
		case at == was[p]:
			delete(progress.Detached[host], p)
		}
	}
	if len(progress.Detached[host]) == 0 {
		delete(progress.Detached, host)
	}
}

// Ahead is how many records of a partition are looked through for one that tells whether a participant is well.
const Ahead = 1024

// doubtful tells whether some record failed with nothing going through since: it may be the participant that fails.
func doubtful(failing map[Ref]Fail) bool {
	for _, f := range failing {
		if !f.OthersThrough {
			return true
		}
	}
	return false
}

// toProbe returns the record to try a participant with that is not well: the first of an author without any record that
// failed, in js or further ahead (far), as another failure of a record that failed would tell little (telling is false).
// Without any such, it is one that failed and has seen nothing go through since; what failed while others went through
// tells nothing, and is not returned.
func (r *round) toProbe(ctx context.Context, t Target, js []*job, failing map[Ref]Fail, exceptions map[Ref]struct{}, reach map[int]int64) (first *job, telling, far bool, err error) {
	skip := map[string]bool{}
	last := map[int]int64{}
	waits := map[int]bool{}
	for _, j := range js {
		p := j.rec.Partition
		last[p] = max(last[p], j.rec.Position)
		waits[p] = waits[p] || j.status == pending
		if f, ok := failing[j.ref()]; ok {
			skip[j.rec.Actor] = true
			if !f.OthersThrough && j.status == pending && first == nil {
				first = j
			}
		}
	}
	if j := oldestPending(js, skip); j != nil {
		return j, true, false, nil
	}
	for _, p := range slices.Sorted(maps.Keys(last)) {
		// Where nothing waits, the participant moves on by itself.
		if !waits[p] || last[p] >= reach[p] {
			continue
		}
		recs, err := r.w.Log.Read(ctx, p, last[p], int(min(Ahead, reach[p]-last[p])))
		if err != nil {
			return nil, false, false, err
		}
		facts := map[string]delivery.Facts{}
		if err := r.readFacts(ctx, map[int][]kernel.Record{p: recs}, facts); err != nil {
			return nil, false, false, err
		}
		for i := range recs {
			if recs[i].Position > reach[p] {
				break
			}
			j := r.job(t, &recs[i], facts)
			if _, ok := exceptions[j.ref()]; ok || j.status != pending || skip[j.rec.Actor] {
				continue
			}
			f, failed := failing[j.ref()]
			if !failed {
				return j, true, true, nil
			}
			skip[j.rec.Actor] = true
			if !f.OthersThrough && first == nil {
				first, far = j, true
			}
		}
	}
	return first, false, far, nil
}

// retry sends the records that failed while others went through, and whose next try has come, to a participant that is
// not well and for which the lease has nothing else. Their failures count for the records only: the wait of the
// participant stays as it is, so that a record that tells more is tried as soon as it comes. One that goes through
// tells that the participant is well.
func (r *round) retry(ctx context.Context, t Target, js []*job, failing map[Ref]Fail) *Unwell {
	var due []*job
	for _, j := range js {
		if _, ok := failing[j.ref()]; ok && j.status == pending && !j.waits {
			due = append(due, j)
		}
	}
	if len(due) == 0 {
		return nil
	}
	u := r.w.sender.to(ctx, r.w.sender.aside, r.holds, t, due, &bodies{relay: r.w.Relay}, nil, false)
	if u != nil && u.RetryAfter > 0 {
		return u // it asks to be left alone
	}
	well := false
	for _, j := range due {
		if j.failed != nil {
			j.alone, j.failed = j.failed, nil
		}
		well = well || j.status != pending
	}
	r.giveUp(t.Host, due, failing)
	if well {
		r.recovered(ctx, t.Host, failing)
	}
	return nil
}

// recovered keeps that a participant is well again. Every record that failed has seen others go through then.
func (r *round) recovered(ctx context.Context, host string, failing map[Ref]Fail) {
	if err := r.w.Store.Recovered(context.WithoutCancel(ctx), host); err != nil {
		r.w.Logger.Error("recording a recovery", "host", host, "error", err)
	}
	for ref, f := range failing {
		f.OthersThrough = true
		failing[ref] = f
	}
	r.mu.Lock()
	r.state.Health[host] = Health{Failing: maps.Clone(failing)}
	r.mu.Unlock()
	r.w.Logger.Info("participant well again", "host", host)
}

// often tells whether a record that failed now has failed often enough to be given up.
func often(failing map[Ref]Fail, j *job, u *Unwell) bool {
	return failing[j.ref()].Tries+1 >= delivery.GiveUpAfter(u.Status)
}

// giveUp gives up the records that failed while others went through, and often enough.
func (r *round) giveUp(host string, js []*job, failing map[Ref]Fail) {
	for _, j := range js {
		if j.status == pending && j.alone != nil && often(failing, j, j.alone) {
			r.stuck(host, j, j.alone)
		}
	}
}

// catchUp sends a participant's jobs: first alone before the others, when the participant is not well. A record that
// failed often enough, while others went through, is given up as the record's problem, not the participant's (ADR-0004
// §5).
func (r *round) catchUp(ctx context.Context, t Target, js []*job, first *job, strict bool) *Unwell {
	b := &bodies{relay: r.w.Relay}
	send := func(js []*job) *Unwell {
		return r.w.sender.to(ctx, r.w.sender.aside, r.holds, t, js, b, nil, strict)
	}
	r.mu.Lock()
	failing := maps.Clone(r.state.Health[t.Host].Failing)
	r.mu.Unlock()
	if first != nil {
		first.waits = false
		u := send([]*job{first})
		if u == nil && first.status == pending {
			return nil // not sent: no time left
		}
		if u != nil {
			return u
		}
		r.recovered(ctx, t.Host, failing)
	}
	u := send(js)
	if u != nil && u.RetryAfter == 0 {
		// Nothing else was there to tell, but others went through since some of them first failed: those tell nothing
		// of the participant.
		var fails []*job
		for _, j := range js {
			switch {
			case j.failed == nil:
			case failing[j.ref()].OthersThrough:
				j.alone, j.failed = j.failed, nil
			default:
				fails = append(fails, j)
			}
		}
		u = together(nil, fails)
	}
	r.giveUp(t.Host, js, failing)
	return u
}

// ref names the job's record.
func (j *job) ref() Ref { return Ref{j.rec.Partition, j.rec.Position} }

// stuck gives up a record that kept failing while others went through.
func (r *round) stuck(host string, j *job, u *Unwell) {
	j.status, j.stuck, j.response = refused, true, u.Reason
	r.w.Logger.Info("record given up: it kept failing while others went through", "host", host, "record", j.rec.ID,
		"reason", u.Reason)
}

// oldestPending returns the first job to send by the time its record was taken, not of the authors skip.
func oldestPending(js []*job, skip map[string]bool) *job {
	var found *job
	for _, j := range js {
		if j.status != pending || skip[j.rec.Actor] {
			continue
		}
		if found == nil || j.rec.Received.Before(found.rec.Received) {
			found = j
		}
	}
	return found
}

func rejoin(progress *Progress, host string, p int) {
	if progress.Rejoined == nil {
		progress.Rejoined = map[string][]int{}
	}
	progress.Rejoined[host] = append(progress.Rejoined[host], p)
}
