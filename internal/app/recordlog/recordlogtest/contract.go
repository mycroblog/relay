// SPDX-License-Identifier: AGPL-3.0-only

// Package recordlogtest holds the contract that every log keeps (ADR-0002 §1).
package recordlogtest

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Log checks a log that holds nothing. rewind moves back the times that the log keeps, as if the duration had passed;
// nil for a log whose broker gives the times, which nobody can move.
func Log(t *testing.T, l recordlog.Log, rewind func(time.Duration)) {
	t.Run("append and read", func(t *testing.T) { appendRead(t, l) })
	t.Run("trim", func(t *testing.T) { trim(t, l, rewind) })
	t.Run("concurrent", func(t *testing.T) { concurrent(t, l) })
}

func record(p int, n int) kernel.Record {
	return kernel.Record{
		ID: fmt.Sprintf("0190a000-0000-7000-8000-%012d", n), Partition: p, Kind: kernel.Create,
		Activity: fmt.Sprintf("https://a.example/activities/%d/%d", p, n), Actor: "https://a.example/users/alice",
		Object: fmt.Sprintf("https://a.example/notes/%d", n), Sender: "a.example", Visibility: kernel.Unlisted, Relayed: n%2 == 0, Create: fmt.Sprintf("https://a.example/c/%d", n),
		Signatures: kernel.Signatures{LD: kernel.Valid, Proof: kernel.Unverifiable},
		Body:       append([]byte(`{"n":`+fmt.Sprint(n)+`,"bytes":"`), 0xe3, 0x81, 0x82, '"', '}'),
	}
}

func same(a, b kernel.Record) bool {
	return a.ID == b.ID && a.Partition == b.Partition && a.Position == b.Position && a.Kind == b.Kind &&
		a.Activity == b.Activity && a.Actor == b.Actor && a.Object == b.Object && a.Sender == b.Sender &&
		a.Visibility == b.Visibility && a.Relayed == b.Relayed && a.Create == b.Create && a.Signatures == b.Signatures && bytes.Equal(a.Body, b.Body) &&
		(a.Received.Sub(b.Received).Abs() < time.Millisecond || b.Received.IsZero())
}

func appendRead(t *testing.T, l recordlog.Log) {
	ctx := t.Context()
	if tail, err := l.Tail(ctx, 1); err != nil || tail != 0 {
		t.Fatalf("empty tail %d %v", tail, err)
	}
	if size, err := l.Size(ctx); err != nil || size != 0 {
		t.Fatalf("empty size %d %v", size, err)
	}
	before := time.Now().Add(-time.Minute)
	in := []kernel.Record{record(1, 1), record(2, 2), record(1, 3), record(1, 4)}
	out, err := l.Append(ctx, in)
	if err != nil || len(out) != len(in) {
		t.Fatal(out, err)
	}
	want := map[int][]int64{1: {1, 2, 3}, 2: {1}}
	got := map[int][]int64{}
	var size int64
	for i, r := range out {
		got[r.Partition] = append(got[r.Partition], r.Position)
		if r.ID != in[i].ID {
			t.Fatalf("%d: %+v", i, r)
		}
		size += r.Size()
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("positions %v, want %v", got, want)
	}
	read, err := l.Read(ctx, 1, 0, 10)
	if err != nil || len(read) != 3 {
		t.Fatal(read, err)
	}
	for i, r := range read {
		if r.Received.Before(before) || r.Received.After(time.Now().Add(time.Minute)) {
			t.Fatalf("read %d: received %v", i, r.Received)
		}
		if !same(r, []kernel.Record{out[0], out[2], out[3]}[i]) {
			t.Fatalf("read %d:\n%+v\n%+v", i, r, out[i])
		}
	}
	if read, err := l.Read(ctx, 1, 1, 1); err != nil || len(read) != 1 || read[0].Position != 2 {
		t.Fatal(read, err)
	}
	if read, err := l.Read(ctx, 1, 3, 10); err != nil || len(read) != 0 {
		t.Fatal(read, err)
	}
	if tail, err := l.Tail(ctx, 1); err != nil || tail != 3 {
		t.Fatal(tail, err)
	}
	if s, err := l.Size(ctx); err != nil || s != size {
		t.Fatalf("size %d %v, want %d", s, err, size)
	}
	out, err = l.Append(ctx, []kernel.Record{record(1, 5)})
	if err != nil || out[0].Position != 4 {
		t.Fatal(out, err)
	}
}

func trim(t *testing.T, l recordlog.Log, rewind func(time.Duration)) {
	pass := rewind
	if pass == nil {
		pass = func(time.Duration) {}
	}
	ctx := t.Context()
	p := 3
	var recs []kernel.Record
	for i := range 5 {
		recs = append(recs, record(p, 100+i))
	}
	out, err := l.Append(ctx, recs)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := l.Size(ctx)
	n, err := l.Trim(ctx, p, 3)
	if err != nil || n != 3 {
		t.Fatal(n, err)
	}
	read, err := l.Read(ctx, p, 0, 10)
	if err != nil || len(read) != 2 || read[0].Position != 4 {
		t.Fatal(read, err)
	}
	after, _ := l.Size(ctx)
	if before-after != out[0].Size()+out[1].Size()+out[2].Size() {
		t.Fatalf("size %d then %d", before, after)
	}
	if n, err := l.Trim(ctx, p, 3); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if tail, err := l.Tail(ctx, p); err != nil || tail != 5 {
		t.Fatal(tail, err)
	}
	pass(time.Minute) // the next is taken later than the rest
	if out, err := l.Append(ctx, []kernel.Record{record(p, 200)}); err != nil || out[0].Position != 6 {
		t.Fatal(out, err)
	}
	tails, err := l.Tails(ctx)
	if err != nil || tails[p] != 6 || tails[1] != 4 || tails[2] != 1 {
		t.Fatalf("tails %v %v", tails, err)
	}
	if _, ok := tails[9]; ok {
		t.Fatal("a partition that never had a record")
	}
	// Nothing held is older than an hour (positions 4 to 6): none of them expired.
	if e, err := l.Expired(ctx, p, time.Hour); err != nil || e >= 4 {
		t.Fatal(e, err)
	}
	// Older than the age. Where no time can be moved, the log is asked as if it were an hour later.
	age := -time.Hour
	if rewind != nil {
		rewind(2 * time.Hour)
		age = time.Hour
	}
	if e, err := l.Expired(ctx, p, age); err != nil || e != 6 {
		t.Fatal(e, err)
	}
	if e, err := l.Expired(ctx, 9, 0); err != nil || e != 0 {
		t.Fatal(e, err)
	}
	// Before a time: what was taken before it.
	all, err := l.Read(ctx, p, 0, 10)
	if err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
	for _, c := range []struct {
		at   time.Time
		want int64
	}{
		{all[0].Received.Add(-time.Hour), 3}, {all[2].Received, all[2].Position - 1}, {time.Now().Add(time.Hour), 6},
	} {
		if b, err := l.Before(ctx, p, c.at); err != nil || b != c.want {
			t.Fatalf("before %v: %d %v, want %d", c.at, b, err, c.want)
		}
	}
	if b, err := l.Before(ctx, 9, time.Now()); err != nil || b != 0 {
		t.Fatal(b, err)
	}
	// Only up to the first that is not expired. Where no time can be moved, what Before tells has to do.
	if rewind == nil {
		return
	}
	if _, err := l.Append(ctx, []kernel.Record{record(p, 201)}); err != nil {
		t.Fatal(err)
	}
	if e, err := l.Expired(ctx, p, time.Hour); err != nil || e != 6 {
		t.Fatal(e, err)
	}
}

// concurrent appends from many callers, while a reader checks that what it reads never has a gap: a position that
// is read was not preceded by one that appears later (ADR-0002 §1.2).
func concurrent(t *testing.T, l recordlog.Log) {
	ctx := t.Context()
	p := 4
	const writers, each = 8, 10
	done := make(chan struct{})
	var readErr error
	var rw sync.WaitGroup
	rw.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			read, err := l.Read(ctx, p, 0, writers*each+1)
			if err != nil {
				readErr = err
				return
			}
			for i, r := range read {
				if r.Position != int64(i+1) {
					readErr = fmt.Errorf("read position %d at %d", r.Position, i)
					return
				}
			}
		}
	})
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				if _, err := l.Append(ctx, []kernel.Record{record(p, 1000+w*each+i)}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	close(done)
	rw.Wait()
	if readErr != nil {
		t.Fatal(readErr)
	}
	read, err := l.Read(ctx, p, 0, writers*each+1)
	if err != nil || len(read) != writers*each {
		t.Fatal(len(read), err)
	}
	seen := map[string]bool{}
	for i, r := range read {
		if r.Position != int64(i+1) || seen[r.ID] {
			t.Fatalf("%d: %d %s", i, r.Position, r.ID)
		}
		seen[r.ID] = true
	}
}

// Inbound checks the side of the log that an inlet needs: l and in are one log that holds nothing.
func Inbound(t *testing.T, l recordlog.Log, in recordlog.Inbound, rewind func(time.Duration)) {
	ctx := t.Context()
	first, err := in.AppendOnce(ctx, []kernel.Record{record(1, 1), record(2, 2), record(1, 3)})
	if err != nil || first[0].Position != 1 || first[1].Position != 1 || first[2].Position != 2 {
		t.Fatalf("%+v %v", first, err)
	}
	// Given again, with one that is new, and twice in one call.
	again, err := in.AppendOnce(ctx, []kernel.Record{record(1, 3), record(1, 4), record(1, 4), record(1, 1)})
	if err != nil || len(again) != 4 || again[0].Position != 0 || again[1].Position != 3 || again[2].Position != 0 || again[3].Position != 0 {
		t.Fatalf("%+v %v", again, err)
	}
	if rs, err := l.Read(ctx, 1, 0, 10); err != nil || len(rs) != 3 || !same(rs[2], again[1]) {
		t.Fatalf("%+v %v", rs, err)
	}
	// The same records from many at once, each in its own order.
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Go(func() {
			var rs []kernel.Record
			for i := range 20 {
				rs = append(rs, record(3, 100+(i*7+w*3)%20))
			}
			if _, err := in.AppendOnce(ctx, rs); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if rs, err := l.Read(ctx, 3, 0, 100); err != nil || len(rs) != 20 || rs[19].Position != 20 {
		t.Fatal(len(rs), err)
	}

	id := record(1, 5).ID
	if _, found, err := in.Spilled(ctx, id); err != nil || found {
		t.Fatal(found, err)
	}
	for range 2 {
		if err := in.Spill(ctx, id, []byte{1, 0, 2}); err != nil {
			t.Fatal(err)
		}
	}
	if d, found, err := in.Spilled(ctx, id); err != nil || !found || !bytes.Equal(d, []byte{1, 0, 2}) {
		t.Fatal(d, found, err)
	}
	if err := in.ForgetInbound(ctx, time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, found, err := in.Spilled(ctx, id); err != nil || !found {
		t.Fatal("forgotten before its time", err)
	}
	if err := in.RemoveSpilled(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, found, err := in.Spilled(ctx, id); err != nil || found {
		t.Fatal(found, err)
	}
	if err := in.Spill(ctx, id, []byte{1}); err != nil {
		t.Fatal(err)
	}
	rewind(2 * time.Hour)
	if err := in.ForgetInbound(ctx, time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, found, err := in.Spilled(ctx, id); err != nil || found {
		t.Fatal("not forgotten", err)
	}
	if rs, err := in.AppendOnce(ctx, []kernel.Record{record(1, 1)}); err != nil || rs[0].Position != 4 {
		t.Fatalf("a forgotten id is new again: %+v %v", rs, err)
	}
}

// Move checks that to takes over the records of from, with their positions and times: to holds what is to be dropped.
func Move(t *testing.T, from, to recordlog.Movable) {
	ctx := t.Context()
	var in []kernel.Record
	for i := range 250 {
		in = append(in, record(1, i))
	}
	in = append(in, record(2, 300), record(5, 301))
	// Long ago, so that a log that gives them the time of the move is found out.
	for i := range in {
		in[i].Received = time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Millisecond)
	}
	if _, err := from.Restore(ctx, in); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]int{{1, 30}, {5, 1}} { // the fifth is empty, and goes on after 1
		if _, err := from.Trim(ctx, c[0], int64(c[1])); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := to.Append(ctx, []kernel.Record{record(1, 900), record(7, 901)}); err != nil {
		t.Fatal(err)
	}
	if _, err := recordlog.Move(ctx, from, to, false); !errors.Is(err, recordlog.ErrNotEmpty) {
		t.Fatal(err)
	}
	n, err := recordlog.Move(ctx, from, to, true)
	if err != nil || n != 221 {
		t.Fatal(n, err)
	}
	all := func(l recordlog.Log, p int) (out []kernel.Record) {
		for after := int64(0); ; after = out[len(out)-1].Position {
			rs, err := l.Read(ctx, p, after, 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(rs) == 0 {
				return out
			}
			out = append(out, rs...)
		}
	}
	for _, p := range []int{1, 2, 5, 7} {
		a, b := all(from, p), all(to, p)
		if len(a) != len(b) {
			t.Fatalf("partition %d: %d records, not %d", p, len(b), len(a))
		}
		for i := range a {
			if time.Since(b[i].Received) < 47*time.Hour || !same(b[i], a[i]) || a[i].Received.Sub(b[i].Received).Abs() >= time.Millisecond {
				t.Fatalf("partition %d:\n%+v\n%+v", p, b[i], a[i])
			}
		}
	}
	for p, want := range map[int]int64{1: 251, 2: 2, 5: 2, 7: 1} {
		out, err := to.Append(ctx, []kernel.Record{record(p, 1000+p)})
		if err != nil || out[0].Position != want {
			t.Fatalf("partition %d goes on at %+v %v, not %d", p, out, err, want)
		}
	}
	a, _ := from.Size(ctx)
	b, _ := to.Size(ctx)
	if more := b - a - int64(4)*record(1, 1001).Size(); more != 0 {
		t.Fatalf("size %d, then %d: %d more", a, b, more)
	}
}
