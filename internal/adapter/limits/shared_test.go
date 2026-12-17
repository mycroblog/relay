// SPDX-License-Identifier: AGPL-3.0-only

package limits_test

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/limits"
	port "github.com/mycroblog/relay/internal/app/limits"
)

func TestValkeyLimiter(t *testing.T) {
	a := limits.Valkey{Client: brokertest.Valkey(t), Prefix: brokertest.Name()}
	b := limits.Valkey{Client: brokertest.Valkey(t), Prefix: a.Prefix}
	r := port.Rate{Burst: 2, Every: 500 * time.Millisecond}
	allow := func(v limits.Valkey, key string) bool {
		ok, err := v.Allow(t.Context(), key, r)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	// now is the clock by which Valkey counts: it may be set while the test waits, and then the test says nothing.
	now := func() time.Time {
		v, err := a.Client.Do(t.Context(), a.Client.B().Time().Build()).AsStrSlice()
		if err != nil || len(v) != 2 {
			t.Fatal(v, err)
		}
		sec, _ := strconv.ParseInt(v[0], 10, 64)
		usec, _ := strconv.ParseInt(v[1], 10, 64)
		return time.Unix(sec, usec*1000)
	}
	for try := range 5 {
		x, y := fmt.Sprintf("x%d", try), fmt.Sprintf("y%d", try)
		server, local := now(), time.Now()
		first := allow(a, x) && allow(b, x) && !allow(a, x) && !allow(b, x)
		other := allow(a, y)
		time.Sleep(550 * time.Millisecond)
		again := allow(b, x) && !allow(a, x)
		took := time.Since(local)
		if step := now().Sub(server) - took; step.Abs() > 20*time.Millisecond || took > 900*time.Millisecond {
			t.Logf("again: the clock was set by %s, and it took %s", step, took)
			continue
		}
		if !first {
			t.Fatal("two at once, over both processes")
		}
		if !other {
			t.Fatal("another key")
		}
		if !again {
			t.Fatal("one more after a while")
		}
		return
	}
	t.Fatal("the clock never went evenly")
}

// The processes of a role divide a limit; one that stops gives its part back.
func TestDivided(t *testing.T) {
	for name, db := range map[string]limits.Processes{"sqlite": sqlite(t), "postgres": postgres(t)} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			start := func(role string) (*limits.Divided, func()) {
				d := &limits.Divided{Processes: db, Role: role, Logger: slog.New(slog.DiscardHandler)}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { defer close(done); d.Run(ctx) }()
				stop := func() { cancel(); <-done }
				t.Cleanup(stop)
				return d, stop
			}
			count := func(role string) int {
				n, err := db.SeeProcess(ctx, role, "counter", time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				return n - 1
			}
			wait := func(role string, n int) {
				for deadline := time.Now().Add(10 * time.Second); count(role) != n; time.Sleep(10 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatalf("%d processes, not %d", count(role), n)
					}
				}
			}
			_, stopFirst := start("delivery")
			wait("delivery", 1)
			start("intake") // another role has its own
			second, _ := start("delivery")
			wait("delivery", 2)
			time.Sleep(200 * time.Millisecond) // the second reads the count after it told
			// The second counts itself, the first and the counter: 6 slots in 3 parts.
			taken := 0
			for {
				sctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				_, err := second.Acquire(sctx, "a.example", 6, time.Minute)
				cancel()
				if err != nil {
					break
				}
				taken++
			}
			if taken != 2 {
				t.Fatalf("%d slots of 6 in 3 parts", taken)
			}
			stopFirst()
			wait("delivery", 1)
			// One that tells nothing for the age counts no more.
			time.Sleep(50 * time.Millisecond)
			if n, err := db.SeeProcess(ctx, "delivery", "late", 20*time.Millisecond); err != nil || n != 1 {
				t.Fatal(n, err)
			}
		})
	}
}

func sqlite(t *testing.T) limits.Processes {
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return d
}

func postgres(t *testing.T) limits.Processes {
	d := dbtest.Postgres(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return d
}
