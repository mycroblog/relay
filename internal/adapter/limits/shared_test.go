// SPDX-License-Identifier: AGPL-3.0-only

package limits_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/limits"
	port "github.com/mycroblog/relay/internal/app/limits"
)

func TestValkeyLimiter(t *testing.T) {
	a := limits.Valkey{Client: brokertest.Valkey(t), Prefix: brokertest.Name()}
	b := limits.Valkey{Client: brokertest.Valkey(t), Prefix: a.Prefix}
	r := port.Rate{Burst: 2, Every: time.Hour}
	allow := func(v limits.Valkey, key string) bool {
		ok, err := v.Allow(t.Context(), key, r)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !allow(a, "x") || !allow(b, "x") || allow(a, "x") || allow(b, "x") {
		t.Fatal("two at once, over both processes")
	}
	if !allow(a, "y") {
		t.Fatal("another key")
	}
	rewind(t, a.Client, a.Prefix, 90*time.Minute)
	if !allow(b, "x") || allow(a, "x") {
		t.Fatal("one more after a while")
	}
}

// The processes of a role divide a limit; one that stops gives its part back.
func TestDivided(t *testing.T) {
	for name, open := range map[string]func(*testing.T) (limits.Processes, any){"sqlite": sqlite, "postgres": postgres} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			ps, db := open(t)
			process := func(role string) *limits.Divided {
				d := &limits.Divided{Processes: ps, Role: role, Logger: slog.New(slog.DiscardHandler)}
				d.Beat(ctx)
				return d
			}
			first := process("delivery")
			process("intake") // another role has its own
			second := process("delivery")
			// The second counts itself and the first: 6 slots in 2 parts.
			ended, cancel := context.WithCancel(ctx)
			cancel() // it takes a slot that is free, and does not wait for one
			taken := 0
			for {
				if _, err := second.Acquire(ended, "a.example", 6, time.Minute); err != nil {
					break
				}
				taken++
			}
			if taken != 3 {
				t.Fatalf("%d slots of 6 in 2 parts", taken)
			}
			count := func() int {
				n, err := ps.SeeProcess(ctx, "delivery", "counter", time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				return n - 1
			}
			if n := count(); n != 2 {
				t.Fatalf("%d processes", n)
			}
			first.Leave(ctx)
			if n := count(); n != 1 {
				t.Fatalf("%d processes once one left", n)
			}
			// One that tells nothing for the age counts no more.
			dbtest.Rewind(t, db)(2 * time.Hour)
			if n := count(); n != 0 {
				t.Fatalf("%d processes that tell nothing", n)
			}
		})
	}
}

// told keeps what a process told of itself.
type told struct {
	mu    sync.Mutex
	beats []time.Time
	left  bool
}

func (p *told) SeeProcess(context.Context, string, string, time.Duration) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.beats = append(p.beats, time.Now())
	return 1, nil
}

func (p *told) RemoveProcess(context.Context, string, string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.left = true
	return nil
}

// A process tells that it runs well within the age, and when it stops. The time is the bubble's: nothing is waited for.
func TestDividedRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &told{}
		d := &limits.Divided{Processes: p, Role: "delivery", Logger: slog.New(slog.DiscardHandler)}
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		go d.Run(ctx)
		time.Sleep(limits.Age) //nolint:forbidigo // the bubble's clock
		cancel()
		synctest.Wait()
		var at []time.Duration
		for _, b := range p.beats {
			at = append(at, b.Sub(start))
		}
		if want := []time.Duration{0, 10 * time.Second, 20 * time.Second, 30 * time.Second}; !slices.Equal(at, want) || !p.left {
			t.Fatal(at, p.left)
		}
	})
}

func sqlite(t *testing.T) (limits.Processes, any) {
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return d, d
}

func postgres(t *testing.T) (limits.Processes, any) {
	d := dbtest.Postgres(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return d, d
}
