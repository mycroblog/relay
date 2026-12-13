// SPDX-License-Identifier: AGPL-3.0-only

package intake

import (
	"context"
	"log/slog"
	"time"
)

// The sweeping of what the intake no longer needs (ADR-0003 §8). Provisional until phase 9.
const (
	SweepEvery = time.Minute
	SweepBatch = 1000
)

// Sweeper removes the expired holds, records and marks of the intake.
type Sweeper struct {
	Store  Store
	Logger *slog.Logger
}

// Run sweeps every SweepEvery until ctx ends.
func (s Sweeper) Run(ctx context.Context) {
	t := time.NewTicker(SweepEvery)
	defer t.Stop()
	for {
		s.Sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sweep removes what expired, a batch at a time, until less than a batch is left.
func (s Sweeper) Sweep(ctx context.Context) {
	for ctx.Err() == nil {
		n, err := s.Store.Sweep(ctx, SweepBatch)
		if err != nil {
			if ctx.Err() == nil {
				s.Logger.WarnContext(ctx, "intake: sweeping failed", "error", err)
			}
			return
		}
		if n < SweepBatch {
			return
		}
	}
}
