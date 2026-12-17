// SPDX-License-Identifier: AGPL-3.0-only

package limits_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/limits"
	port "github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
)

func TestSlots(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { slots(t, &limits.MemorySlots{}, synctest.Wait) })
	})
	t.Run("divided", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { slots(t, &limits.Divided{}, synctest.Wait) })
	})
	t.Run("valkey", func(t *testing.T) {
		t.Parallel()
		c := &counted{Client: brokertest.Valkey(t)}
		v := limits.Valkey{Client: c, Prefix: brokertest.Name()}
		slots(t, v, func() {
			// The one that asks was refused once it asks again.
			from := c.asked.Load()
			kerneltest.Eventually(t, "it asks again and again", func() bool { return c.asked.Load() >= from+3 })
		})
		// A holder that vanished frees its slot after the hold.
		if _, err := v.Acquire(t.Context(), "d.example", 1, time.Hour); err != nil {
			t.Fatal(err)
		}
		rewind(t, c, v.Prefix, 2*time.Hour)
		release, err := v.Acquire(t.Context(), "d.example", 1, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		release()
	})
}

// counted counts what Valkey is asked.
type counted struct {
	valkey.Client
	asked atomic.Int64
}

func (c *counted) Do(ctx context.Context, cmd valkey.Completed) valkey.ValkeyResult {
	defer c.asked.Add(1)
	return c.Client.Do(ctx, cmd)
}

// rewind moves back the times that the limits keep in Valkey, which compares them with its own clock, as if the
// duration had passed.
func rewind(t *testing.T, c valkey.Client, prefix string, by time.Duration) {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	found, err := c.Do(ctx, c.B().Scan().Cursor(0).Match(prefix+".*").Count(1_000_000).Build()).AsScanEntry()
	must(err)
	if found.Cursor != 0 || len(found.Elements) == 0 {
		t.Fatalf("%+v", found)
	}
	for _, k := range found.Elements {
		kind, err := c.Do(ctx, c.B().Type().Key(k).Build()).ToString()
		must(err)
		if kind == "hash" { // a rate
			must(c.Do(ctx, c.B().Hincrby().Key(k).Field("at").Increment(-by.Microseconds()).Build()).Error())
			continue
		}
		holders, err := c.Do(ctx, c.B().Zrange().Key(k).Min("0").Max("-1").Build()).AsStrSlice()
		must(err)
		for _, h := range holders {
			must(c.Do(ctx, c.B().Zincrby().Key(k).Increment(-float64(by.Microseconds())).Member(h).Build()).Error())
		}
	}
}

// slots is the contract of every adapter of the slots. settled returns once whoever waits for a slot was refused.
func slots(t *testing.T, m port.Slots, settled func()) {
	acquire := func(key string, n int) func() {
		t.Helper()
		release, err := m.Acquire(t.Context(), key, n, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	// As many as there are, and the next once one is given back.
	first, second, third := acquire("a.example", 3), acquire("a.example", 3), acquire("a.example", 3)
	got := make(chan func(), 1)
	go func() {
		release, err := m.Acquire(t.Context(), "a.example", 3, time.Minute)
		if err != nil {
			t.Error(err)
		}
		got <- release
	}()
	settled()
	select {
	case <-got:
		t.Fatal("four in three slots")
	default:
	}
	first()
	first() // once only: it does not free another's
	fourth := kerneltest.Receive(t, "a slot that was given back", got)
	for _, release := range []func(){second, third, fourth} {
		release()
	}
	// Never more, with many at once.
	var running atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			release, err := m.Acquire(t.Context(), "a.example", 3, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			if n := running.Add(1); n > 3 {
				t.Errorf("%d at once", n)
			}
			runtime.Gosched()
			running.Add(-1)
			release()
		})
	}
	wg.Wait()
	// Another key has its own slots; a wait ends with its context.
	release := acquire("b.example", 1)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { _, err := m.Acquire(ctx, "b.example", 1, time.Minute); ended <- err }()
	settled()
	select {
	case err := <-ended:
		t.Fatal("two in one slot, or it did not wait:", err)
	default:
	}
	cancel()
	if err := kerneltest.Receive(t, "the wait ends", ended); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	acquire("c.example", 1)()
	release()
	acquire("b.example", 1)()
}
