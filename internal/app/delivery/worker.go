// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/domain/delivery"
)

// The pace of the workers.
const (
	// Idle is how often a worker looks for work when nothing wakes it.
	Idle = 2 * time.Second
	// EmptyLag is how many records of a partition a group without members may be behind.
	EmptyLag = 64
	// Rounds is how many leases a process delivers to the groups of at once.
	Rounds = 16
)

// Run takes leases with work and delivers them, Rounds at once, until ctx ends or stop is closed. A wake-up of the
// records sends it looking at once (ADR-0002 §7). A lease that only waits for participants out of its group does not
// count among the Rounds.
func (w *Worker) Run(ctx context.Context, stop <-chan struct{}, bell wake.Bell) {
	w.init()
	var rounds sync.WaitGroup
	defer rounds.Wait()
	slots := make(chan struct{}, Rounds)
	type ended struct {
		lease [2]int
		heard int
		moved bool
		err   error
	}
	ends := make(chan ended, 1)
	freed := make(chan struct{}, 1) // a round gave its slot away
	heard := 0                      // how many wake-ups came
	// Leases that had nothing that could move are left alone until something is heard, or for Idle.
	rest := map[[2]int]bool{}
	t := time.NewTicker(Idle)
	defer t.Stop()
	for {
		failed := false
		select {
		case slots <- struct{}{}:
			l, ok, err := w.next(ctx, rest)
			if err != nil && ctx.Err() == nil {
				failed = true
				w.Logger.ErrorContext(ctx, "looking for what to deliver", "error", err)
			}
			if !ok {
				<-slots
				break
			}
			at := heard
			rounds.Go(func() {
				holds := true
				moved, err := w.round(ctx, stop, l, func() {
					<-slots
					holds = false
					select {
					case freed <- struct{}{}:
					default:
					}
				}, func() { slots <- struct{}{}; holds = true })
				if holds {
					<-slots
				}
				select {
				case ends <- ended{[2]int{l.Group, l.Range}, at, moved, err}:
				case <-stop:
				case <-ctx.Done():
				}
			})
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			default:
				continue
			}
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case e := <-ends:
			if e.err != nil && ctx.Err() == nil {
				w.Logger.ErrorContext(ctx, "delivering", "error", e.err)
			}
			if (!e.moved || e.err != nil) && e.heard == heard {
				rest[e.lease] = true
			}
			if !failed {
				continue
			}
		case <-freed:
			if !failed {
				continue
			}
		case <-bell.Woken(wake.Records):
			heard++
			clear(rest)
			w.sender.tell()
		case <-t.C:
			clear(rest)
		}
		if failed { // the database does not answer: not at once again
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-t.C:
			}
		}
	}
}

// next takes a lease with work, but none of those in rest.
func (w *Worker) next(ctx context.Context, rest map[[2]int]bool) (Lease, bool, error) {
	candidates, err := w.candidates(ctx)
	if err != nil {
		return Lease{}, false, err
	}
	for _, c := range candidates {
		if rest[c] {
			continue
		}
		if l, ok, err := w.Store.Acquire(ctx, c[0], c[1], LeaseHold); ok || err != nil {
			return l, ok, err
		}
	}
	return Lease{}, false, nil
}

// candidates finds the leases with work, in an order of chance: the processes look at the same.
func (w *Worker) candidates(ctx context.Context) ([][2]int, error) {
	ov, err := w.Store.Overview(ctx)
	if err != nil {
		return nil, err
	}
	ts, err := w.Targets(ctx)
	if err != nil {
		return nil, err
	}
	tails, err := w.Log.Tails(ctx)
	if err != nil {
		return nil, err
	}
	w.Metrics.behind(ctx, ov, ts, tails)
	out := Plan(ov, ts, tails, w.now())
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out, nil
}

// Once takes a lease with work, if there is one, and delivers it. A lease that moved nothing, as a group that waits
// for the attributes of posts does, gives way to the next. It reports whether anything moved.
func (w *Worker) Once(ctx context.Context, stop <-chan struct{}) (bool, error) {
	candidates, err := w.candidates(ctx)
	if err != nil {
		return false, err
	}
	for _, c := range candidates {
		l, ok, err := w.Store.Acquire(ctx, c[0], c[1], LeaseHold)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		moved, err := w.Round(ctx, stop, l)
		if moved || err != nil {
			return moved, err
		}
		select {
		case <-stop:
			return false, nil
		default:
		}
	}
	return false, nil
}

// Plan finds the leases with work, as group and range: a group behind the log's tail, or a participant out of the
// group that can be sent to and is behind it (ADR-0004 §6).
func Plan(ov Overview, ts Targets, tails map[int]int64, now time.Time) [][2]int {
	out := map[[2]int]bool{}
	for g := range delivery.AllGroups {
		// A group that delivers to nobody follows the log now and then: only so that the log can be trimmed.
		var lag int64
		if len(ts.Serving(g)) == 0 {
			lag = EmptyLag
		}
		for rng := range delivery.Ranges(ov.Width) {
			for _, p := range delivery.PartitionsOf(rng, ov.Width) {
				if tails[p] > ov.Positions[[2]int{g, p}]+lag {
					out[[2]int{g, rng}] = true
					break
				}
			}
		}
	}
	for host, parts := range ov.Detached {
		t, ok := ts[host]
		if !ok || !t.Member() || !t.Sending {
			continue
		}
		if h, bad := ov.Health[host]; bad && h.Failures > 0 && h.NextTry.After(now) {
			continue
		}
		// Behind the group, or caught up with it and to be put back.
		for p := range parts {
			out[[2]int{t.Group(), p / ov.Width}] = true
		}
	}
	var list [][2]int
	for k := range out {
		if !ov.Leased[k] {
			list = append(list, k)
		}
	}
	return list
}
