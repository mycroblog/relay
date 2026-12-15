// SPDX-License-Identifier: AGPL-3.0-only

package limits

import (
	"context"
	"crypto/rand"
	"log/slog"
	"sync/atomic"
	"time"

	port "github.com/mycroblog/relay/internal/app/limits"
)

// How often a process tells that it runs, and after how long without it, it counts no more.
const (
	beatEvery = 10 * time.Second
	beatAge   = 35 * time.Second
)

// Processes keeps which processes run in a role, in the database.
type Processes interface {
	SeeProcess(ctx context.Context, role, id string, age time.Duration) (int, error)
	RemoveProcess(ctx context.Context, role, id string) error
}

// Divided shares limits through the database without a write per use: the processes of a role tell the database
// that they run, and each takes an equal part of every limit (ADR-0004 §3). A process gets at least one, so with more
// processes than a limit allows, the limit is the number of processes. The zero value counts one process.
type Divided struct {
	Processes Processes
	Role      string
	Logger    *slog.Logger

	limiter Memory
	slots   MemorySlots
	count   atomic.Int64
}

var (
	_ port.Limiter = (*Divided)(nil)
	_ port.Slots   = (*Divided)(nil)
)

func (d *Divided) processes() int { return max(int(d.count.Load()), 1) }

// Run tells that the process runs, until ctx ends.
func (d *Divided) Run(ctx context.Context) {
	id := rand.Text()
	t := time.NewTicker(beatEvery)
	defer t.Stop()
	for {
		n, err := d.Processes.SeeProcess(ctx, d.Role, id, beatAge)
		switch {
		case err == nil:
			d.count.Store(int64(n))
		case ctx.Err() == nil:
			d.Logger.WarnContext(ctx, "counting the processes that share the limits", "role", d.Role, "error", err)
		}
		select {
		case <-ctx.Done():
			out, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if err := d.Processes.RemoveProcess(out, d.Role, id); err != nil {
				d.Logger.WarnContext(out, "leaving the processes that share the limits", "role", d.Role, "error", err)
			}
			return
		case <-t.C:
		}
	}
}

// Allow implements port.Limiter.
func (d *Divided) Allow(ctx context.Context, key string, r port.Rate) (bool, error) {
	n := d.processes()
	return d.limiter.Allow(ctx, key, port.Rate{Burst: max(r.Burst/n, 1), Every: r.Every * time.Duration(n)})
}

// Acquire implements port.Slots.
func (d *Divided) Acquire(ctx context.Context, key string, n int, hold time.Duration) (func(), error) {
	return d.slots.Acquire(ctx, key, max(n/d.processes(), 1), hold)
}
