// SPDX-License-Identifier: AGPL-3.0-only

// Package inlettest holds the contract that every inlet of the log keeps (ADR-0002 §6).
package inlettest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
)

// DB is the log in the database.
type DB interface {
	recordlog.Log
	recordlog.Inbound
}

// failing is the database side that fails now and then, before or after it has done its work.
type failing struct {
	recordlog.Inbound
	calls atomic.Int64
}

var errFailed = errors.New("the database failed, for the test")

func (f *failing) AppendOnce(ctx context.Context, rs []kernel.Record) ([]kernel.Record, error) {
	n := f.calls.Add(1)
	if n%5 == 2 {
		return nil, errFailed
	}
	out, err := f.Inbound.AppendOnce(ctx, rs)
	if n%5 == 4 {
		return nil, errFailed // the broker gives them again, and they are in the log already
	}
	return out, err
}

func record(author, n int, body []byte) kernel.Record {
	actor := fmt.Sprintf("https://a.example/users/%d", author)
	id, _ := uuid.NewV7()
	return kernel.Record{
		ID: id.String(), Partition: kernel.PartitionOf(actor), Kind: kernel.Create, Activity: fmt.Sprintf("%s/%d", actor, n), Actor: actor,
		Object: fmt.Sprintf("%s/notes/%d", actor, n), Sender: "a.example", Visibility: kernel.Public,
		Signatures: kernel.Signatures{LD: kernel.Valid, Proof: kernel.Absent}, Body: body,
	}
}

// Inlet checks an inlet: in takes the records, and run moves them to db until its context ends. Two processes run it.
func Inlet(t *testing.T, db DB, in recordlog.Log, run func(ctx context.Context, g *recordlog.Ingester)) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const authors, each = 8, 15
	want := make([][]kernel.Record, authors)
	// The records of an author one after another, each once the one before was taken.
	var wg sync.WaitGroup
	for a := range authors {
		wg.Go(func() {
			for n := range each {
				r := record(a, n, fmt.Appendf(nil, `{"n":%d}`, n))
				out, err := in.Append(ctx, []kernel.Record{r})
				if err != nil || len(out) != 1 || out[0].ID != r.ID {
					t.Errorf("%d/%d: %+v %v", a, n, out, err)
					return
				}
				want[a] = append(want[a], r)
			}
		})
	}
	wg.Wait()
	// Several at once, the last as large as a record is, and not to be compressed.
	large := make([]byte, intake.MaxActivity)
	_, _ = rand.Read(large)
	last := []kernel.Record{record(0, 100, []byte("{}")), record(1, 100, []byte("{}")), record(0, 101, large)}
	if _, err := in.Append(ctx, last); err != nil {
		t.Fatal(err)
	}
	want[0] = append(want[0], last[0], last[2])
	want[1] = append(want[1], last[1])
	if t.Failed() {
		return
	}

	took := make(chan struct{}, 1)
	var runs sync.WaitGroup
	fails := &failing{Inbound: db}
	for range 2 {
		g, err := recordlog.NewIngester(fails, func() {
			select {
			case took <- struct{}{}:
			default:
			}
		}, 100, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		runs.Go(func() { run(ctx, g) })
	}
	got := func(a int) []kernel.Record {
		var out []kernel.Record
		actor := want[a][0].Actor
		for after := int64(0); ; {
			rs, err := db.Read(ctx, kernel.PartitionOf(actor), after, 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(rs) == 0 {
				return out
			}
			for _, r := range rs {
				after = r.Position
				if r.Actor == actor {
					out = append(out, r)
				}
			}
		}
	}
	arrived := func() bool {
		for a := range authors {
			if len(got(a)) < len(want[a]) {
				return false
			}
		}
		return true
	}
	kerneltest.Eventually(t, "the records arrive", arrived)
	kerneltest.Receive(t, "the ingester tells that it took some", took)
	// What would come twice comes before what its author does next: the inlet keeps their order.
	for a := range authors {
		r := record(a, 200, []byte("{}"))
		if _, err := in.Append(ctx, []kernel.Record{r}); err != nil {
			t.Fatal(err)
		}
		want[a] = append(want[a], r)
	}
	kerneltest.Eventually(t, "the last records arrive", arrived)
	for a := range authors {
		rs := got(a)
		if len(rs) != len(want[a]) {
			t.Fatalf("author %d: %d records, not %d", a, len(rs), len(want[a]))
		}
		for i, r := range rs {
			if w := want[a][i]; r.ID != w.ID || r.Activity != w.Activity || !bytes.Equal(r.Body, w.Body) {
				t.Fatalf("author %d: %s at %d, not %s", a, r.Activity, i, w.Activity)
			}
		}
	}
	for _, r := range last {
		kerneltest.Eventually(t, "a spilled record is removed", func() bool {
			_, found, err := db.Spilled(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			return !found
		})
	}
	cancel()
	runs.Wait()
}
