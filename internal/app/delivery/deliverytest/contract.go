// SPDX-License-Identifier: AGPL-3.0-only

// Package deliverytest holds the contract that every store of the delivery keeps, and checks of the delivery on
// a real store and log.
package deliverytest

import (
	"errors"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/attribute"
	app "github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
)

// Env is a store and a log on one database that holds nothing yet.
type Env struct {
	Store app.Store
	Log   recordlog.Log
	// Attributes is the history of the posts' attributes, on the same database.
	Attributes attribute.Store
	// Rewind moves back every time that the database holds, as if the duration had passed. Stamped tells that the log
	// is outside of it, and that its times stay as the broker gave them.
	Rewind  func(by time.Duration)
	Stamped bool
	// Width is the width of a new database.
	Width int
}

// Store checks a store, on a new database for each part.
func Store(t *testing.T, open func(t *testing.T) Env) {
	for name, f := range map[string]func(*testing.T, Env){
		"width": width, "leases": leases, "progress": progress, "health": health, "tally": tallies,
		"reservations": reservations, "floors": floors, "forget": forget,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := open(t)
			if name != "width" {
				if err := e.Store.SetWidth(t.Context(), app.DefaultWidth); err != nil {
					t.Fatal(err)
				}
			}
			f(t, e)
		})
	}
}

func width(t *testing.T, e Env) {
	ctx := t.Context()
	if w, err := e.Store.Width(ctx); err != nil || w != e.Width {
		t.Fatal(w, err)
	}
	for _, w := range []int{0, kernel.Partitions + 1} {
		if err := e.Store.SetWidth(ctx, w); !errors.Is(err, app.ErrWidth) {
			t.Fatal(w, err)
		}
	}
	if err := e.Store.SetWidth(kerneltest.Asked(ctx, "width.set"), 4); err != nil {
		t.Fatal(err)
	}
	if w, err := e.Store.Width(ctx); err != nil || w != 4 {
		t.Fatal(w, err)
	}
	kerneltest.Changes(t, app.Module, e.Store.Changes, kerneltest.Want{Action: "width.set", Target: "width", Before: e.Width, After: 4})
}

func acquire(t *testing.T, s app.Store, group, rng int, hold time.Duration) (app.Lease, bool) {
	t.Helper()
	l, ok, err := s.Acquire(t.Context(), group, rng, hold)
	if err != nil {
		t.Fatal(err)
	}
	return l, ok
}

func leases(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	before := time.Now()
	l, ok := acquire(t, s, 3, 1, time.Minute)
	if !ok || l.Group != 3 || l.Range != 1 || l.Width != app.DefaultWidth || l.Until.Before(before.Add(30*time.Second)) ||
		l.Until.After(time.Now().Add(90*time.Second)) {
		t.Fatalf("%+v %v", l, ok)
	}
	if _, ok := acquire(t, s, 3, 1, time.Minute); ok {
		t.Fatal("held twice")
	}
	if _, ok := acquire(t, s, 3, delivery.Ranges(app.DefaultWidth), time.Minute); ok {
		t.Fatal("a range past the partitions")
	}
	// A commit extends the lease; one of a generation that is gone is refused, and keeps nothing.
	l2, _, err := s.Commit(ctx, l, app.Progress{Positions: map[int]int64{8: 5}}, 2*time.Minute)
	if err != nil || !l2.Until.After(l.Until) || l2.Generation != l.Generation {
		t.Fatal(l2, err)
	}
	if err := s.Release(ctx, l2); err != nil {
		t.Fatal(err)
	}
	l3, ok := acquire(t, s, 3, 1, time.Minute)
	if !ok || l3.Generation <= l.Generation {
		t.Fatalf("taken again: %+v %v", l3, ok)
	}
	if _, _, err := s.Commit(ctx, l2, app.Progress{Positions: map[int]int64{8: 9}}, time.Minute); !errors.Is(err, app.ErrLost) {
		t.Fatal(err)
	}
	if st, err := s.Load(ctx, l3); err != nil || st.Positions[8] != 5 {
		t.Fatal(st, err)
	}
	// A lease that ran out is lost, and can be taken.
	short, ok := acquire(t, s, 4, 0, -time.Minute)
	if !ok {
		t.Fatal("not taken")
	}
	if _, _, err := s.Commit(ctx, short, app.Progress{}, time.Minute); !errors.Is(err, app.ErrLost) {
		t.Fatal(err)
	}
	l5, ok := acquire(t, s, 4, 0, time.Minute)
	if !ok {
		t.Fatal("a lease that ran out was not given")
	}
	// A new width is given only once the leases of the old one have ended.
	if err := s.SetWidth(ctx, 16); err != nil {
		t.Fatal(err)
	}
	if _, ok := acquire(t, s, 5, 0, time.Minute); ok {
		t.Fatal("a lease of the new width while old ones are held")
	}
	ov, err := s.Overview(ctx)
	if err != nil || ov.Width != 16 || len(ov.Leased) != 0 {
		t.Fatalf("%+v %v", ov, err)
	}
	if err := s.Release(ctx, l3); err != nil {
		t.Fatal(err)
	}
	if _, ok := acquire(t, s, 5, 0, time.Minute); ok {
		t.Fatal("a lease of the new width while an old one is held")
	}
	if err := s.Release(ctx, l5); err != nil {
		t.Fatal(err)
	}
	l4, ok := acquire(t, s, 3, 3, time.Minute)
	if !ok || l4.Width != 16 || len(l4.Partitions()) != 16 || l4.Partitions()[0] != 48 {
		t.Fatalf("%+v %v", l4, ok)
	}
	ov, err = s.Overview(ctx)
	if err != nil || !ov.Leased[[2]int{3, 3}] || len(ov.Leased) != 1 || ov.Positions[[2]int{3, 8}] != 5 {
		t.Fatalf("%+v %v", ov, err)
	}
}

func progress(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	l, _ := acquire(t, s, 2, 0, time.Minute) // partitions 0 to 7
	p := app.Progress{
		Positions:  map[int]int64{0: 10, 1: 20},
		Detached:   map[string]map[int]int64{"a.example": {0: 4, 1: 20}, "b.example": {2: 1}},
		Exceptions: map[string][]app.Ref{"a.example": {{Partition: 0, Position: 6}, {Partition: 0, Position: 8}}},
	}
	l, _, err := s.Commit(ctx, l, p, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.Load(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	a := st.Detached["a.example"]
	if st.Positions[0] != 10 || st.Positions[1] != 20 || a.Positions[0] != 4 || a.Positions[1] != 20 ||
		len(a.Exceptions) != 2 || st.Detached["b.example"].Positions[2] != 1 {
		t.Fatalf("%+v", st)
	}
	// Moving on drops the exceptions it passed; putting back drops the partition's row and its exceptions.
	p = app.Progress{
		Detached: map[string]map[int]int64{"a.example": {0: 6}},
		Rejoined: map[string][]int{"a.example": {1}, "b.example": {2}},
	}
	if l, _, err = s.Commit(ctx, l, p, time.Minute); err != nil {
		t.Fatal(err)
	}
	st, err = s.Load(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	a = st.Detached["a.example"]
	if _, ok := st.Detached["b.example"]; ok || a.Positions[0] != 6 || len(a.Positions) != 1 || len(a.Exceptions) != 1 {
		t.Fatalf("%+v", st)
	}
	if _, ok := a.Exceptions[app.Ref{Partition: 0, Position: 8}]; !ok {
		t.Fatalf("%+v", a.Exceptions)
	}
	// A lease of other partitions does not see them.
	other, _ := acquire(t, s, 2, 1, time.Minute)
	if st, err := s.Load(ctx, other); err != nil || len(st.Detached) != 0 || len(st.Positions) != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	ov, err := s.Overview(ctx)
	if err != nil || ov.Detached["a.example"][0] != 6 || len(ov.Known) != 1 || ov.Known[0] != "a.example" {
		t.Fatalf("%+v %v", ov, err)
	}
	// Given up: counted by reason; the last are kept with their record.
	var gs []app.GivenUp
	for i := range app.RecentKept + 3 {
		gs = append(gs, app.GivenUp{Host: "a.example", Reason: app.Refused, Count: 1, Record: "r" + string(rune('a'+i)),
			Activity: "https://x.example/a", Response: "status 410: gone"})
	}
	gs = append(gs, app.GivenUp{Host: "a.example", Reason: app.Expired, Count: 7})
	if _, _, err := s.Commit(ctx, l, app.Progress{GivenUp: gs}, time.Minute); err != nil {
		t.Fatal(err)
	}
	rep, err := s.Report(ctx, "a.example")
	if err != nil || rep.Counts[app.Refused] != app.RecentKept+3 || rep.Counts[app.Expired] != 7 || len(rep.Recent) != app.RecentKept {
		t.Fatalf("%+v %v", rep, err)
	}
	last := rep.Recent[0]
	if last.Record != "r"+string(rune('a'+app.RecentKept+2)) || last.Reason != app.Refused || last.Response != "status 410: gone" ||
		time.Since(last.At) > time.Hour {
		t.Fatalf("%+v", last)
	}
}

func health(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	before := time.Now()
	stuck := app.Ref{Partition: 3, Position: 9}
	if rep, err := s.Report(ctx, "a.example"); err != nil || !rep.Taken.IsZero() || !rep.Failed.IsZero() || rep.Failure != "" {
		t.Fatalf("before any try: %+v %v", rep, err)
	}
	h, err := s.Unwell(ctx, "a.example", app.Unwell{Reason: "status 503", Records: []app.Ref{stuck}})
	if err != nil || h.Failures != 1 || h.NextTry.Before(before.Add(delivery.MinBackoff/2)) {
		t.Fatalf("%+v %v", h, err)
	}
	// While its next try has not come, more failures count once.
	if h, err = s.Unwell(ctx, "a.example", app.Unwell{Reason: "status 503", Records: []app.Ref{stuck}}); err != nil || h.Failures != 1 {
		t.Fatalf("%+v %v", h, err)
	}
	// It asked to be left alone for longer.
	if h, err = s.Unwell(ctx, "a.example", app.Unwell{Reason: "status 429", RetryAfter: time.Hour}); err != nil ||
		h.NextTry.Before(before.Add(59*time.Minute)) {
		t.Fatalf("%+v %v", h, err)
	}
	if ok, err := s.Probe(ctx, "a.example", time.Minute); err != nil || ok {
		t.Fatal("probed before the time", ok, err)
	}
	e.Rewind(2 * time.Hour)
	ov, err := s.Overview(ctx)
	if err != nil || ov.Health["a.example"].Failures != 1 || ov.Health["a.example"].NextTry.After(time.Now()) ||
		ov.Health["a.example"].Reason != "status 429" {
		t.Fatalf("%+v %v", ov.Health, err)
	}
	if ok, err := s.Probe(ctx, "a.example", time.Minute); err != nil || !ok {
		t.Fatal("not probed", ok, err)
	}
	if ok, err := s.Probe(ctx, "a.example", time.Minute); err != nil || ok {
		t.Fatal("probed twice", ok, err)
	}
	// A failed probe counts, and waits longer.
	before = time.Now()
	if h, err = s.Unwell(ctx, "a.example", app.Unwell{Reason: "timeout", Records: []app.Ref{stuck}}); err != nil || h.Failures != 2 ||
		h.NextTry.Before(before.Add(delivery.MinBackoff*3/2)) {
		t.Fatalf("%+v %v", h, err)
	}
	if err := s.Recovered(ctx, "a.example"); err != nil {
		t.Fatal(err)
	}
	// The operator sees the last success and failure, the failure after it recovered too.
	if err := s.Took(ctx, []string{"b.example", "a.example", "b.example"}); err != nil {
		t.Fatal(err)
	}
	if rep, err := s.Report(ctx, "a.example"); err != nil || time.Since(rep.Taken).Abs() > time.Minute || time.Since(rep.Failed) > 3*time.Hour ||
		rep.Failed.IsZero() || rep.Failure != "timeout" {
		t.Fatalf("%+v %v", rep, err)
	}
	// Well again; the records that failed are kept, each with its own count, to tell whether they fail while others
	// go through.
	other := app.Ref{Partition: 3, Position: 12}
	if _, err := s.Unwell(ctx, "a.example", app.Unwell{Reason: "status 500", Records: []app.Ref{other}}); err != nil {
		t.Fatal(err)
	}
	ov, err = s.Overview(ctx)
	if f := ov.Health["a.example"].Failing; err != nil || len(f) != 2 || f[stuck].Tries != 3 || !f[stuck].OthersThrough ||
		f[other].Tries != 1 || f[other].OthersThrough {
		t.Fatalf("%+v %v", ov.Health, err)
	}
	if err := s.Recovered(ctx, "a.example"); err != nil {
		t.Fatal(err)
	}
	l, _ := acquire(t, s, 0, 0, time.Minute)
	// One that fails while others go through waits by itself: the participant is well.
	alone := app.Ref{Partition: 4, Position: 2}
	before = time.Now()
	for range 2 {
		if _, _, err := s.Commit(ctx, l, app.Progress{Failed: map[string][]app.Ref{"c.example": {alone}}}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if ov, err := s.Overview(ctx); err != nil || ov.Health["c.example"].Failures != 0 || ov.Health["c.example"].Failing[alone].Tries != 2 ||
		!ov.Health["c.example"].Failing[alone].OthersThrough || ov.Health["c.example"].Failing[alone].NextTry.Sub(before) < delivery.MinBackoff*3/2 {
		t.Fatalf("%+v %v", ov.Health, err)
	}
	// Past the first of them.
	if _, _, err := s.Commit(ctx, l, app.Progress{Detached: map[string]map[int]int64{"a.example": {3: 9}}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if ov, err := s.Overview(ctx); err != nil || len(ov.Health["a.example"].Failing) != 1 || ov.Health["a.example"].Failing[other].Tries != 1 {
		t.Fatalf("%+v %v", ov.Health, err)
	}
	if _, _, err := s.Commit(ctx, l, app.Progress{Unwell: map[string]app.Unwell{"b.example": {Reason: "status 502"}}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Load(ctx, l); err != nil || st.Health["b.example"].Failures != 1 || st.Health["b.example"].Reason != "status 502" {
		t.Fatalf("%+v %v", st.Health, err)
	}
}

func tallies(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	l, _ := acquire(t, s, 0, 0, time.Minute)
	for _, c := range []struct {
		tally app.Tally
		want  int
	}{
		{app.Tally{Refused: 3}, 3}, {app.Tally{Refused: 2}, 5}, {app.Tally{Taken: true, Refused: 1}, 1}, {app.Tally{Taken: true}, 0},
	} {
		var refusals map[string]int
		var err error
		l, refusals, err = s.Commit(ctx, l, app.Progress{Tallies: map[string]app.Tally{"a.example": c.tally}}, time.Minute)
		if err != nil || refusals["a.example"] != c.want {
			t.Fatalf("%+v: %v %v", c.tally, refusals, err)
		}
	}
}

func reservations(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	l, _ := acquire(t, s, 0, 0, time.Minute)
	now := time.Now()
	p := app.Progress{Reservations: []app.Reservation{
		{Host: "a.example", Record: app.Ref{Partition: 1, Position: 5}, Form: delivery.AsOriginal, At: now.Add(-time.Minute)},
		{Host: "a.example", Record: app.Ref{Partition: 1, Position: 6}, Form: delivery.AnnounceCreate, At: now.Add(time.Hour)},
		{Host: "b.example", Record: app.Ref{Partition: 2, Position: 3}, Form: delivery.AsOriginal, At: now.Add(-time.Minute)},
	}}
	if _, _, err := s.Commit(ctx, l, p, time.Minute); err != nil {
		t.Fatal(err)
	}
	// Made twice, kept once.
	if _, _, err := s.Commit(ctx, l, p, time.Minute); err != nil {
		t.Fatal(err)
	}
	// Not while its participant waits for its next try.
	if _, err := s.Unwell(ctx, "b.example", app.Unwell{Reason: "status 503"}); err != nil {
		t.Fatal(err)
	}
	due, err := s.Due(ctx, 10, time.Minute)
	if err != nil || len(due) != 1 || due[0].Host != "a.example" || due[0].Record.Position != 5 || due[0].Form != delivery.AsOriginal || due[0].Token == "" {
		t.Fatalf("%+v %v", due, err)
	}
	if again, err := s.Due(ctx, 10, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("claimed twice: %+v %v", again, err)
	}
	if err := s.Postpone(ctx, due[0], -time.Minute); err != nil {
		t.Fatal(err)
	}
	e.Rewind(time.Hour + time.Minute)
	due, err = s.Due(ctx, 10, time.Minute)
	if err != nil || len(due) != 3 {
		t.Fatalf("%+v %v", due, err)
	}
	for _, r := range due {
		var g *app.GivenUp
		if r.Host == "b.example" {
			g = &app.GivenUp{Host: r.Host, Reason: app.Expired, Count: 1}
		}
		if err := s.Finish(ctx, r, g); err != nil {
			t.Fatal(err)
		}
	}
	e.Rewind(time.Hour)
	if due, err := s.Due(ctx, 10, time.Minute); err != nil || len(due) != 0 {
		t.Fatalf("%+v %v", due, err)
	}
	if rep, err := s.Report(ctx, "b.example"); err != nil || rep.Counts[app.Expired] != 1 || len(rep.Recent) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	// One that a holder no longer holds is not finished by it.
	l, _ = acquire(t, s, 0, 0, time.Minute)
	if _, _, err := s.Commit(ctx, l, app.Progress{Reservations: p.Reservations[:1]}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, app.Reservation{Host: "a.example", Record: app.Ref{Partition: 1, Position: 5}, Token: "another"}, nil); err != nil {
		t.Fatal(err)
	}
	if due, err := s.Due(ctx, 10, time.Minute); err != nil || len(due) != 1 {
		t.Fatalf("%+v %v", due, err)
	}
}

func floors(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	if f, err := s.Floors(ctx, 2); err != nil || len(f) != 0 {
		t.Fatal(f, err)
	}
	commit := func(group int, p app.Progress) {
		t.Helper()
		l, ok := acquire(t, s, group, 0, time.Minute)
		if !ok {
			t.Fatal("not taken")
		}
		if _, _, err := s.Commit(ctx, l, p, time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := s.Release(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	commit(0, app.Progress{Positions: map[int]int64{1: 10, 2: 10, 3: 10}})
	// A group that has not moved in a partition is at 0 there.
	if f, err := s.Floors(ctx, 2); err != nil || len(f) != 0 {
		t.Fatal(f, err)
	}
	commit(1, app.Progress{Positions: map[int]int64{1: 7, 2: 12, 3: 10}, Detached: map[string]map[int]int64{"a.example": {2: 4}},
		Reservations: []app.Reservation{{Host: "b.example", Record: app.Ref{Partition: 3, Position: 6}, Form: delivery.AsOriginal, At: time.Now()}}})
	f, err := s.Floors(ctx, 2)
	if err != nil || len(f) != 3 || f[1] != 7 || f[2] != 4 || f[3] != 5 {
		t.Fatal(f, err)
	}
}

func forget(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	l, _ := acquire(t, s, 0, 0, time.Minute)
	p := app.Progress{
		Detached:     map[string]map[int]int64{"a.example": {1: 1}, "b.example": {1: 1}},
		Exceptions:   map[string][]app.Ref{"a.example": {{Partition: 1, Position: 3}}},
		Reservations: []app.Reservation{{Host: "a.example", Record: app.Ref{Partition: 1, Position: 2}, Form: delivery.AsOriginal, At: time.Now()}},
		GivenUp:      []app.GivenUp{{Host: "a.example", Reason: app.Refused, Count: 1, Record: "r", Activity: "x", Response: "y"}},
		Tallies:      map[string]app.Tally{"a.example": {Refused: 1}},
		Unwell:       map[string]app.Unwell{"a.example": {Reason: "status 500"}},
	}
	if _, _, err := s.Commit(ctx, l, p, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.Forget(ctx, "a.example"); err != nil {
		t.Fatal(err)
	}
	ov, err := s.Overview(ctx)
	if err != nil || len(ov.Known) != 1 || ov.Known[0] != "b.example" || len(ov.Health) != 0 || len(ov.Detached) != 1 {
		t.Fatalf("%+v %v", ov, err)
	}
	if rep, err := s.Report(ctx, "a.example"); err != nil || len(rep.Counts) != 0 || len(rep.Recent) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}

}
