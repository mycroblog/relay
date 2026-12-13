// SPDX-License-Identifier: AGPL-3.0-only

package recordlog

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// AppendTimeout bounds one append of a batch: the batch does not end with the caller that started it. Provisional
// until phase 9 (project/plan/implementation.md).
const AppendTimeout = 10 * time.Second

// Batcher appends the records that arrive in a process at the same time in one append, and so in one
// transaction of a database (ADR-0002 §4). While one append runs, the records that arrive wait, and go together
// in the next.
type Batcher struct {
	Log
	Max int // the most records in one append

	mu      sync.Mutex
	waiting []*appendCall
	running bool
}

type appendCall struct {
	records []kernel.Record
	out     []kernel.Record
	err     error
	done    chan struct{}
}

// NewBatcher returns a batcher of the log that appends at most max records at once.
func NewBatcher(l Log, max int) *Batcher { return &Batcher{Log: l, Max: max} }

// Append implements Log. When ctx ends while the records wait, it returns the error of ctx, and the records may
// still be appended.
func (b *Batcher) Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	c := &appendCall{records: records, done: make(chan struct{})}
	b.mu.Lock()
	b.waiting = append(b.waiting, c)
	if !b.running {
		b.running = true
		b.mu.Unlock()
		go b.drain(context.WithoutCancel(ctx))
	} else {
		b.mu.Unlock()
	}
	select {
	case <-c.done:
		return c.out, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// drain appends the waiting calls in batches until none waits.
func (b *Batcher) drain(ctx context.Context) {
	for {
		b.mu.Lock()
		if len(b.waiting) == 0 {
			b.running = false
			b.mu.Unlock()
			return
		}
		n, size := 0, 0
		for n < len(b.waiting) && (n == 0 || size+len(b.waiting[n].records) <= b.Max) {
			size += len(b.waiting[n].records)
			n++
		}
		batch := slices.Clone(b.waiting[:n])
		b.waiting = slices.Delete(b.waiting, 0, n)
		b.mu.Unlock()

		var all []kernel.Record
		for _, c := range batch {
			all = append(all, c.records...)
		}
		actx, cancel := context.WithTimeout(ctx, AppendTimeout)
		out, err := b.Log.Append(actx, all)
		cancel()
		for _, c := range batch {
			if err == nil {
				c.out, out = out[:len(c.records):len(c.records)], out[len(c.records):]
			}
			c.err = err
			close(c.done)
		}
	}
}
