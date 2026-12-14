// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// detached delivers to the group's participants that are out of it, from their own positions up to the group's,
// and puts back those that caught up (ADR-0004 §4). A participant that is not well gets one record when its time
// has come; if that goes through, the rest follow. It reports whether anything was sent or moved.
func (r *round) detached(ctx context.Context) (bool, error) {
	now := r.w.now()
	progress := Progress{}
	type plan struct {
		target Target
		jobs   []*job
		probe  bool
		strict bool
	}
	var plans []plan
	starts := map[string]map[int]int64{}
	for _, host := range slices.Sorted(maps.Keys(r.state.Detached)) {
		d := r.state.Detached[host]
		t, ok := r.targets[host]
		if !ok || !t.Member() || t.Group() != r.lease.Group || !t.Sending {
			continue // paused, waiting for its Accept, in another group, or gone: the patrol forgets those
		}
		probe := false
		if r.unwell(host) {
			if r.state.Health[host].NextTry.After(now) {
				continue
			}
			claimed, err := r.w.Store.Probe(ctx, host, SendTimeout+Margin)
			if err != nil {
				return false, err
			}
			if !claimed {
				continue
			}
			probe = true
		}
		starts[host] = map[int]int64{}
		var js []*job
		for _, p := range slices.Sorted(maps.Keys(d.Positions)) {
			if _, ok := r.held[host][p]; ok {
				continue // the group it came from is not through what was taken before it came
			}
			at, group := d.Positions[p], r.state.Positions[p]
			if at >= group {
				rejoin(&progress, host, p)
				continue
			}
			recs, err := r.w.Log.Read(ctx, p, at, int(min(int64(r.perPartition()), group-at)))
			if err != nil {
				return false, err
			}
			if err := r.readFacts(ctx, map[int][]kernel.Record{p: recs}); err != nil {
				return false, err
			}
			next := group
			if len(recs) > 0 {
				next = min(recs[0].Position-1, group)
			}
			if next > at { // records that left the log before it had them (ADR-0002 §8)
				lost := next - at
				for ref := range d.Exceptions {
					if ref.Partition == p && ref.Position > at && ref.Position <= next {
						lost--
					}
				}
				if lost > 0 {
					progress.GivenUp = append(progress.GivenUp, GivenUp{Host: host, Reason: Expired, Count: lost})
				}
				detach(&progress, host, p, next)
			}
			starts[host][p] = next
			for i := range recs {
				if recs[i].Position > group {
					break
				}
				j := r.job(t, &recs[i])
				if _, ok := d.Exceptions[Ref{p, recs[i].Position}]; ok {
					j.status = already
				}
				js = append(js, j)
			}
		}
		if len(js) > 0 {
			plans = append(plans, plan{target: t, jobs: js, probe: probe, strict: len(d.Exceptions) >= delivery.MaxExceptions})
		}
	}
	failures := map[string]*Unwell{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, pl := range plans {
		wg.Go(func() {
			u := r.catchUp(ctx, pl.target, pl.jobs, pl.probe, pl.strict)
			if u != nil {
				mu.Lock()
				failures[pl.target.Host] = u
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for _, pl := range plans {
		host := pl.target.Host
		r.settle(&progress, host, pl.jobs, failures[host], func(p int) int64 { return starts[host][p] }, true, false)
	}
	// Back in the group where it caught up; positions that did not move need no writing.
	for host, parts := range progress.Detached {
		for p, at := range parts {
			switch was, ok := r.state.Detached[host].Positions[p]; {
			case at >= r.state.Positions[p]:
				delete(parts, p)
				rejoin(&progress, host, p)
			case ok && was == at:
				delete(parts, p)
			}
		}
		if len(parts) == 0 {
			delete(progress.Detached, host)
		}
	}
	if progress.Empty() {
		return false, nil
	}
	return true, r.commit(ctx, progress)
}

// catchUp sends a participant's jobs. A probe sends the oldest first, alone. A record that keeps failing while
// another author's goes through is given up as the record's problem, not the participant's (ADR-0004 §5): once it
// failed StuckAfter times, if the participant was well again meanwhile, or if the probe gets another author's
// record through.
func (r *round) catchUp(ctx context.Context, t Target, js []*job, probe, strict bool) *Unwell {
	send := func(js []*job) *Unwell { return r.w.sender.to(ctx, r.lease.Until, t, js, r.bodies, strict) }
	h := r.state.Health[t.Host]
	// stuck reports whether the record that failed is to be given up.
	stuck := func(u *Unwell) bool {
		return h.Stuck == u.Stuck && h.StuckTries+1 >= delivery.StuckAfter && h.OthersThrough
	}
	giveUp := func(u *Unwell) bool {
		i := slices.IndexFunc(js, func(j *job) bool { return Ref{j.rec.Partition, j.rec.Position} == u.Stuck })
		if i < 0 {
			return false
		}
		r.stuck(t.Host, js[i], u)
		h = Health{}
		return true
	}
	if probe {
		first := oldestPending(js, "")
		if first == nil {
			return nil // nothing to try with: it stays as it is until there is
		}
		u := send([]*job{first})
		if u == nil && first.status == pending {
			return nil // not sent: no time left
		}
		if u != nil && (!stuck(u) || !giveUp(u)) {
			if h.Stuck != u.Stuck || h.StuckTries+1 < delivery.StuckAfter {
				return u
			}
			other := oldestPending(js, first.rec.Actor)
			if other == nil {
				return u
			}
			if u2 := send([]*job{other}); u2 != nil || other.status == pending {
				if u2 != nil {
					u2.Stuck = u.Stuck
					return u2
				}
				return u
			}
			giveUp(u)
		}
		if err := r.w.Store.Recovered(context.WithoutCancel(ctx), t.Host); err != nil {
			r.w.Logger.Error("recording a recovery", "host", t.Host, "error", err)
		}
		delete(r.state.Health, t.Host)
		h.Failures, h.OthersThrough = 0, h.StuckTries > 0
		r.w.Logger.Info("participant well again", "host", t.Host)
	}
	for {
		u := send(js)
		if u == nil || !stuck(u) || !giveUp(u) {
			return u
		}
	}
}

// stuck gives up a record that kept failing while others went through.
func (r *round) stuck(host string, j *job, u *Unwell) {
	j.status, j.stuck, j.response = refused, true, u.Reason
	r.w.Logger.Info("record given up: it kept failing while others went through", "host", host, "record", j.rec.ID,
		"reason", u.Reason)
}

// oldestPending returns the first job to send by the time its record was taken, not of the author skip.
func oldestPending(js []*job, skip string) *job {
	var found *job
	for _, j := range js {
		if j.status != pending || j.rec.Actor == skip {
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
