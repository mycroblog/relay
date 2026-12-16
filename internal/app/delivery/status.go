// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Status is how the delivery to a participant fares, for the operator and its administrator (FR-402, FR-404).
type Status struct {
	Group    int
	Detached bool // out of its group, catching up on its own (ADR-0004 §4)
	// Behind counts the records of the log after its position, whether or not they go to it.
	Behind int64
	// Health is nil while it is well.
	Health *Health
	Report Report
}

// Admin is the operations of the delivery that the admin API asks for.
type Admin struct {
	Store Store
	Log   recordlog.Log
}

// Status returns how the delivery to the participant at host fares; conditioned tells whether it has a condition
// of its own.
func (a *Admin) Status(ctx context.Context, host string, conditioned bool) (Status, error) {
	ov, err := a.Store.Overview(ctx)
	if err != nil {
		return Status{}, err
	}
	tails, err := a.Log.Tails(ctx)
	if err != nil {
		return Status{}, err
	}
	s := Status{Group: delivery.GroupOf(host, conditioned)}
	detached, out := ov.Detached[host]
	s.Detached = out && len(detached) > 0
	for p, tail := range tails {
		at := ov.Positions[[2]int{s.Group, p}]
		if pos, ok := detached[p]; ok {
			at = pos
		}
		s.Behind += max(tail-at, 0)
	}
	if h, ok := ov.Health[host]; ok && (h.Failures > 0 || len(h.Failing) > 0) {
		s.Health = &h
	}
	s.Report, err = a.Store.Report(ctx, host)
	return s, err
}

// Width returns the width of the leases in force.
func (a *Admin) Width(ctx context.Context) (int, error) { return a.Store.Width(ctx) }

// SetWidth changes the width of the leases (ADR-0004 §2). ErrWidth when it is not valid.
func (a *Admin) SetWidth(ctx context.Context, width int) error {
	w, err := a.Store.Width(ctx)
	if err != nil || w == width {
		return err
	}
	return a.Store.SetWidth(kernel.Doing(ctx, "width.set"), width)
}
