// SPDX-License-Identifier: AGPL-3.0-only

package limits_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/limits"
	port "github.com/mycroblog/relay/internal/app/limits"
)

func TestSlots(t *testing.T) {
	t.Run("memory", func(t *testing.T) { slots(t, &limits.MemorySlots{}) })
	t.Run("divided", func(t *testing.T) { slots(t, &limits.Divided{}) })
	t.Run("valkey", func(t *testing.T) {
		t.Parallel()
		v := limits.Valkey{Client: brokertest.Valkey(t), Prefix: brokertest.Name()}
		slots(t, v)
		// A holder that vanished frees its slot after the hold.
		if _, err := v.Acquire(t.Context(), "d.example", 1, 300*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		release, err := v.Acquire(t.Context(), "d.example", 1, time.Minute)
		if took := time.Since(start); err != nil || took < 200*time.Millisecond {
			t.Fatal(took, err)
		}
		release()
	})
}

// slots is the contract of every adapter of the slots.
func slots(t *testing.T, m port.Slots) {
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
