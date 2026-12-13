// SPDX-License-Identifier: AGPL-3.0-only

package limits_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/limits"
)

func TestMemorySlots(t *testing.T) {
	var m limits.MemorySlots
	var running, most atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			release, err := m.Acquire(t.Context(), "a.example", 3, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			n := running.Add(1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			running.Add(-1)
			release()
			release() // once only
		})
	}
	wg.Wait()
	if most.Load() != 3 {
		t.Fatalf("at most %d at once", most.Load())
	}
	// Another key has its own slots; a wait ends with its context.
	release, _ := m.Acquire(t.Context(), "b.example", 1, time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := m.Acquire(ctx, "b.example", 1, time.Minute); err == nil {
		t.Fatal("two in one slot")
	}
	if r, err := m.Acquire(t.Context(), "c.example", 1, time.Minute); err != nil {
		t.Fatal(err)
	} else {
		r()
	}
	release()
	if r, err := m.Acquire(t.Context(), "b.example", 1, time.Minute); err != nil {
		t.Fatal(err)
	} else {
		r()
	}
}
