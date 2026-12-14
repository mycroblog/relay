// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"log/slog"
	"time"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// PatrolEvery is how often the patrol goes round. Provisional until phase 9.
const PatrolEvery = time.Minute

// Patrol trims the log and forgets the participants that left (ADR-0002 §8, ADR-0004 §6).
type Patrol struct {
	Store     Store
	Log       recordlog.Log
	Targets   func(ctx context.Context) (Targets, error)
	Retention func(ctx context.Context) (time.Duration, error)
	// Filled returns how far the attributes of the posts were read: the log is not trimmed past it before the
	// retention ends (ADR-0008 §4).
	Filled func(ctx context.Context) (map[int]int64, error)
	// Sweeps remove what else has expired: the history of posts, the moves between groups.
	Sweeps []func(ctx context.Context) error
	Logger *slog.Logger
}

// Run goes round until ctx ends.
func (p *Patrol) Run(ctx context.Context) {
	t := time.NewTicker(PatrolEvery)
	defer t.Stop()
	for {
		if err := p.Once(ctx); err != nil && ctx.Err() == nil {
			p.Logger.ErrorContext(ctx, "patrolling the delivery", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once trims the log, forgets who left, and sweeps.
func (p *Patrol) Once(ctx context.Context) error {
	if err := p.trim(ctx); err != nil {
		return err
	}
	if err := p.forget(ctx); err != nil {
		return err
	}
	for _, sweep := range p.Sweeps {
		if err := sweep(ctx); err != nil {
			return err
		}
	}
	return nil
}

// trim removes what every group, participant out of its group and reservation has done with, and what is older
// than the retention: those that had not read it count it as given up when they come to it.
func (p *Patrol) trim(ctx context.Context) error {
	floors, err := p.Store.Floors(ctx, delivery.AllGroups)
	if err != nil {
		return err
	}
	retention, err := p.Retention(ctx)
	if err != nil {
		return err
	}
	filled, err := p.Filled(ctx)
	if err != nil {
		return err
	}
	for part := range kernel.Partitions {
		cut, err := p.Log.Expired(ctx, part, retention)
		if err != nil {
			return err
		}
		through := max(min(floors[part], filled[part]), cut)
		if through <= 0 {
			continue
		}
		n, err := p.Log.Trim(ctx, part, through)
		if err != nil {
			return err
		}
		if n > 0 {
			p.Logger.DebugContext(ctx, "log trimmed", "partition", part, "through", through, "records", n)
		}
	}
	return nil
}

// forget removes what the delivery keeps of participants that are not members any more.
func (p *Patrol) forget(ctx context.Context) error {
	ov, err := p.Store.Overview(ctx)
	if err != nil {
		return err
	}
	ts, err := p.Targets(ctx)
	if err != nil {
		return err
	}
	for _, host := range ov.Known {
		if t, ok := ts[host]; ok && t.Member() {
			continue
		}
		if err := p.Store.Forget(ctx, host); err != nil {
			return err
		}
		p.Logger.InfoContext(ctx, "delivery state forgotten", "host", host)
	}
	return nil
}
