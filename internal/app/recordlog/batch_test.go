// SPDX-License-Identifier: AGPL-3.0-only

package recordlog_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// slowLog numbers the records it appends. Each append waits until gate is closed or gives a value.
type slowLog struct {
	recordlog.Log
	mu      sync.Mutex
	next    int64
	batches []int
	gate    chan struct{}
	fail    error
}

func (l *slowLog) Append(_ context.Context, rs []kernel.Record) ([]kernel.Record, error) {
	<-l.gate
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		return nil, l.fail
	}
	l.batches = append(l.batches, len(rs))
	out := make([]kernel.Record, len(rs))
	for i, r := range rs {
		l.next++
		r.Position = l.next
		out[i] = r
	}
	return out, nil
}

func TestBatcher(t *testing.T) { synctest.Test(t, batches) }

func batches(t *testing.T) {
	l := &slowLog{gate: make(chan struct{})}
	b := recordlog.NewBatcher(l, 3)
	var wg sync.WaitGroup
	for i := range 7 {
		wg.Go(func() {
			out, err := b.Append(t.Context(), []kernel.Record{{Activity: string(rune('a' + i))}})
			if err != nil || len(out) != 1 || out[0].Activity != string(rune('a'+i)) || out[0].Position == 0 {
				t.Errorf("%d: %+v %v", i, out, err)
			}
		})
	}
	synctest.Wait() // the calls queue behind the first append
	close(l.gate)
	wg.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, n := range l.batches {
		if n > 3 {
			t.Fatalf("a batch of %d", n)
		}
		total += n
	}
	if total != 7 || len(l.batches) != 3 { // the first alone, and the six that waited in threes
		t.Fatalf("batches %v", l.batches)
	}
}

func TestBatcherError(t *testing.T) {
	l := &slowLog{gate: make(chan struct{}), fail: errors.New("down")}
	close(l.gate)
	b := recordlog.NewBatcher(l, 10)
	if _, err := b.Append(t.Context(), []kernel.Record{{}}); !errors.Is(err, l.fail) {
		t.Fatal(err)
	}
}

func TestBatcherCanceled(t *testing.T) {
	l := &slowLog{gate: make(chan struct{})}
	b := recordlog.NewBatcher(l, 10)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Append(ctx, []kernel.Record{{}}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(l.gate) // the append still runs
}
