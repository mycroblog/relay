// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/domain/delivery"
)

// The pace of the workers. Provisional until phase 9.
const (
	// Idle is how often a worker looks for work when nothing wakes it.
	Idle = 2 * time.Second
	// Rounds is how many leases a process delivers at once.
	Rounds = 4
)

// Run takes leases with work and delivers them until ctx ends or stop is closed. A wake-up of the records sends it
// looking at once (ADR-0002 §7).
func (w *Worker) Run(ctx context.Context, stop <-chan struct{}, bell wake.Bell) {
	t := time.NewTicker(Idle)
	defer t.Stop()
	for {
		did, err := w.Once(ctx, stop)
		if err != nil && ctx.Err() == nil {
			w.Logger.ErrorContext(ctx, "delivering", "error", err)
		}
		if did && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-bell.Woken(wake.Records):
		case <-t.C:
		}
	}
}

// Once takes a lease with work, if there is one, and delivers it. A lease that moved nothing, as a group that waits
// for the attributes of posts does, gives way to the next. It reports whether anything moved.
func (w *Worker) Once(ctx context.Context, stop <-chan struct{}) (bool, error) {
	ov, err := w.Store.Overview(ctx)
	if err != nil {
		return false, err
	}
	ts, err := w.Targets(ctx)
	if err != nil {
		return false, err
	}
	tails, err := w.Log.Tails(ctx)
	if err != nil {
		return false, err
	}
	candidates := Plan(ov, ts, tails, w.now())
	rand.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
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
		for rng := range delivery.Ranges(ov.Width) {
			for _, p := range delivery.PartitionsOf(rng, ov.Width) {
				if tails[p] > ov.Positions[[2]int{g, p}] {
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
