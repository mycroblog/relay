// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/deliverygen"
	app "github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/domain/delivery"
)

// DeliveryStore is the store of the delivery module. Every write goes through the one write connection, so a
// commit sees and fences its lease in the same step (ADR-0004 §2).
type DeliveryStore struct{ db *DB }

var _ app.Store = DeliveryStore{}

// Delivery returns the store of the delivery module.
func (d *DB) Delivery() DeliveryStore { return DeliveryStore{d} }

func (s DeliveryStore) q() *deliverygen.Queries  { return deliverygen.New(s.db.Read) }
func (s DeliveryStore) qw() *deliverygen.Queries { return deliverygen.New(s.db.Write) }

func (s DeliveryStore) inTx(ctx context.Context, f func(q *deliverygen.Queries) error) error {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(deliverygen.New(tx)); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// secondsOf turns the seconds that a query computed into a duration.
func secondsOf(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func width(ctx context.Context, q *deliverygen.Queries) (int, error) {
	w, err := q.Width(ctx)
	if err != nil || len(w) == 0 {
		return app.SingleWidth, err
	}
	return int(w[0]), nil
}

// Width implements app.Store.
func (s DeliveryStore) Width(ctx context.Context) (int, error) { return width(ctx, s.q()) }

// SetWidth implements app.Store.
func (s DeliveryStore) SetWidth(ctx context.Context, w int) error {
	if !delivery.ValidWidth(w) {
		return app.ErrWidth
	}
	return s.inTx(ctx, func(q *deliverygen.Queries) error {
		before, err := width(ctx, q)
		if err != nil {
			return err
		}
		if err := q.PutWidth(ctx, int64(w)); err != nil {
			return err
		}
		a, ok := asked(ctx, "width", before, w)
		if !ok {
			return nil
		}
		return q.AddChange(ctx, deliverygen.AddChangeParams(a))
	})
}

// Changes implements app.Store.
func (s DeliveryStore) Changes(ctx context.Context, c kernel.Changes) ([]kernel.Change, error) {
	at, id := untilParams(c.Until)
	rows, err := s.q().Changes(ctx, deliverygen.ChangesParams{Target: c.Target, UntilAt: at, UntilID: id, Lim: limitOf(c.Limit)})
	if err != nil {
		return nil, err
	}
	return changesOf(app.Module, rows, func(r deliverygen.DeliveryChange) changeRow { return changeRow(r) })
}

// Acquire implements app.Store.
func (s DeliveryStore) Acquire(ctx context.Context, group, rng int, hold time.Duration) (app.Lease, bool, error) {
	before := time.Now()
	var l app.Lease
	var ok bool
	err := s.inTx(ctx, func(q *deliverygen.Queries) error {
		w, err := width(ctx, q)
		if err != nil || rng >= delivery.Ranges(w) {
			return err
		}
		if n, err := q.OtherWidthLeased(ctx, int64(w)); err != nil || n > 0 {
			return err
		}
		rows, err := q.AcquireLease(ctx, deliverygen.AcquireLeaseParams{Grp: int64(group), Width: int64(w), Rng: int64(rng), HoldSeconds: seconds(hold)})
		if err != nil || len(rows) == 0 {
			return err
		}
		l = app.Lease{Group: group, Range: rng, Width: w, Generation: rows[0].Generation, Until: before.Add(secondsOf(rows[0].Column2))}
		ok = true
		return nil
	})
	return l, ok, err
}

// Load implements app.Store.
func (s DeliveryStore) Load(ctx context.Context, l app.Lease) (app.State, error) {
	before := time.Now()
	parts := l.Partitions()
	first, last := int64(parts[0]), int64(parts[len(parts)-1])
	q := s.q()
	st := app.State{Positions: map[int]int64{}, Detached: map[string]app.Detached{}}
	pos, err := q.GroupPositions(ctx, deliverygen.GroupPositionsParams{Grp: int64(l.Group), First: first, Last: last})
	if err != nil {
		return st, err
	}
	for _, p := range pos {
		st.Positions[int(p.Partition)] = p.Position
	}
	det, err := q.DetachedIn(ctx, deliverygen.DetachedInParams{First: first, Last: last})
	if err != nil {
		return st, err
	}
	for _, d := range det {
		detached(st.Detached, d.Host).Positions[int(d.Partition)] = d.Position
	}
	joined, err := q.JoinedIn(ctx, deliverygen.JoinedInParams{First: first, Last: last})
	if err != nil {
		return st, err
	}
	st.Joined = map[string]map[int]time.Time{}
	for _, j := range joined {
		since, err := parseTime(j.Since)
		if err != nil {
			return st, err
		}
		if st.Joined[j.Host] == nil {
			st.Joined[j.Host] = map[int]time.Time{}
		}
		st.Joined[j.Host][int(j.Partition)] = since
	}
	exc, err := q.ExceptionsIn(ctx, deliverygen.ExceptionsInParams{First: first, Last: last})
	if err != nil {
		return st, err
	}
	for _, e := range exc {
		if d, ok := st.Detached[e.Host]; ok {
			d.Exceptions[app.Ref{Partition: int(e.Partition), Position: e.Position}] = struct{}{}
		}
	}
	ref, err := q.Refusing(ctx)
	if err != nil {
		return st, err
	}
	st.Refusals = make(map[string]int, len(ref))
	for _, r := range ref {
		st.Refusals[r.Host] = int(r.Refusals)
	}
	st.Health, err = s.health(ctx, before)
	return st, err
}

func detached(m map[string]app.Detached, host string) app.Detached {
	d, ok := m[host]
	if !ok {
		d = app.Detached{Positions: map[int]int64{}, Exceptions: map[app.Ref]struct{}{}}
		m[host] = d
	}
	return d
}

func (s DeliveryStore) health(ctx context.Context, before time.Time) (map[string]app.Health, error) {
	rows, err := s.q().Health(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]app.Health, len(rows))
	for _, r := range rows {
		out[r.Host] = app.Health{Failures: int(r.Failures), Reason: r.Reason, NextTry: before.Add(secondsOf(r.Wait))}
	}
	failing, err := s.q().Failing(ctx)
	for _, f := range failing {
		h := out[f.Host]
		if h.Failing == nil {
			h.Failing = map[app.Ref]app.Fail{}
		}
		h.Failing[app.Ref{Partition: int(f.Partition), Position: f.Position}] = app.Fail{Tries: int(f.Tries), NextTry: before.Add(secondsOf(f.Wait)), OthersThrough: f.OthersThrough == 1}
		out[f.Host] = h
	}
	return out, err
}

// dropDone drops what is kept of a participant's records in a partition up to a position.
func dropDone(ctx context.Context, q *deliverygen.Queries, host string, part int, at int64) error {
	if err := q.DropFailing(ctx, deliverygen.DropFailingParams{Host: host, Partition: int64(part), Position: at}); err != nil {
		return err
	}
	return q.DropExceptions(ctx, deliverygen.DropExceptionsParams{Host: host, Partition: int64(part), Position: at})
}

// Commit implements app.Store.
func (s DeliveryStore) Commit(ctx context.Context, l app.Lease, p app.Progress, hold time.Duration) (app.Lease, map[string]int, error) {
	before := time.Now()
	refusals := map[string]int{}
	err := s.inTx(ctx, func(q *deliverygen.Queries) error {
		rem, err := q.RenewLease(ctx, deliverygen.RenewLeaseParams{HoldSeconds: seconds(hold), Grp: int64(l.Group),
			Width: int64(l.Width), Rng: int64(l.Range), Generation: l.Generation})
		if err != nil {
			return err
		}
		if len(rem) == 0 {
			return app.ErrLost
		}
		l.Until = before.Add(secondsOf(rem[0]))
		for host, j := range p.Joined {
			for _, part := range j.Partitions {
				if err := q.SetJoined(ctx, deliverygen.SetJoinedParams{Host: host, Partition: int64(part), Since: formatTime(j.Since)}); err != nil {
					return err
				}
				if j.Keep {
					continue
				}
				if err := q.DropDetached(ctx, deliverygen.DropDetachedParams{Host: host, Partition: int64(part)}); err != nil {
					return err
				}
				if err := dropDone(ctx, q, host, part, math.MaxInt64); err != nil {
					return err
				}
			}
		}
		for host, parts := range p.Fallen {
			for part, at := range parts {
				if err := q.FallDetached(ctx, deliverygen.FallDetachedParams{Host: host, Partition: int64(part), Position: at}); err != nil {
					return err
				}
			}
		}
		for part, at := range p.Positions {
			if err := q.SetPosition(ctx, deliverygen.SetPositionParams{Grp: int64(l.Group), Partition: int64(part), Position: at}); err != nil {
				return err
			}
		}
		for host, parts := range p.Detached {
			for part, at := range parts {
				if err := q.SetDetached(ctx, deliverygen.SetDetachedParams{Host: host, Partition: int64(part), Position: at}); err != nil {
					return err
				}
				if err := dropDone(ctx, q, host, part, at); err != nil {
					return err
				}
			}
		}
		for host, refs := range p.Exceptions {
			for _, ref := range refs {
				if err := q.AddException(ctx, deliverygen.AddExceptionParams{Host: host, Partition: int64(ref.Partition), Position: ref.Position}); err != nil {
					return err
				}
			}
		}
		for host, parts := range p.Rejoined {
			for _, part := range parts {
				if err := q.DropDetached(ctx, deliverygen.DropDetachedParams{Host: host, Partition: int64(part)}); err != nil {
					return err
				}
				if err := dropDone(ctx, q, host, part, math.MaxInt64); err != nil {
					return err
				}
			}
		}
		for _, r := range p.Reservations {
			if err := q.Reserve(ctx, deliverygen.ReserveParams{Host: r.Host, Partition: int64(r.Record.Partition),
				Position: r.Record.Position, Form: string(r.Form), SendAt: formatTime(r.At)}); err != nil {
				return err
			}
		}
		if err := givenUp(ctx, q, p.GivenUp); err != nil {
			return err
		}
		for host, t := range p.Tallies {
			n, err := tally(ctx, q, host, t)
			if err != nil {
				return err
			}
			refusals[host] = n
		}
		for host, refs := range p.Failed {
			for _, ref := range refs {
				tries, err := q.CountFailingAlone(ctx, deliverygen.CountFailingAloneParams{Host: host, Partition: int64(ref.Partition), Position: ref.Position})
				if err != nil {
					return err
				}
				if err := q.PutOffFailing(ctx, deliverygen.PutOffFailingParams{WaitSeconds: seconds(delivery.Backoff(int(tries), 0)), Host: host,
					Partition: int64(ref.Partition), Position: ref.Position}); err != nil {
					return err
				}
			}
		}
		for host, u := range p.Unwell {
			if _, err := unwell(ctx, q, host, u, before); err != nil {
				return err
			}
		}
		return nil
	})
	return l, refusals, err
}

func tally(ctx context.Context, q *deliverygen.Queries, host string, t app.Tally) (int, error) {
	params := deliverygen.TallyRefusedParams{Host: host, Refused: int64(t.Refused)}
	if t.Taken {
		n, err := q.TallyTaken(ctx, deliverygen.TallyTakenParams(params))
		return int(n), err
	}
	n, err := q.TallyRefused(ctx, params)
	return int(n), err
}

func givenUp(ctx context.Context, q *deliverygen.Queries, gs []app.GivenUp) error {
	trim := map[string]bool{}
	for _, g := range gs {
		if g.Count <= 0 {
			continue
		}
		if err := q.CountGivenUp(ctx, deliverygen.CountGivenUpParams{Host: g.Host, Reason: string(g.Reason), Total: g.Count}); err != nil {
			return err
		}
		if g.Record == "" {
			continue
		}
		if err := q.AddRecentGivenUp(ctx, deliverygen.AddRecentGivenUpParams{Host: g.Host, Reason: string(g.Reason),
			RecordID: g.Record, Activity: g.Activity, Response: g.Response}); err != nil {
			return err
		}
		trim[g.Host] = true
	}
	for host := range trim {
		cut, err := q.RecentCutoff(ctx, deliverygen.RecentCutoffParams{Host: host, Keep: app.RecentKept})
		if err != nil {
			return err
		}
		if len(cut) > 0 {
			if err := q.TrimRecentGivenUp(ctx, deliverygen.TrimRecentGivenUpParams{Host: host, ID: cut[0]}); err != nil {
				return err
			}
		}
	}
	return nil
}

func unwell(ctx context.Context, q *deliverygen.Queries, host string, u app.Unwell, before time.Time) (app.Health, error) {
	failures, err := q.MarkUnwell(ctx, deliverygen.MarkUnwellParams{Host: host, Reason: u.Reason})
	if err != nil {
		return app.Health{}, err
	}
	for _, ref := range u.Records {
		if err := q.CountFailing(ctx, deliverygen.CountFailingParams{Host: host, Partition: int64(ref.Partition), Position: ref.Position}); err != nil {
			return app.Health{}, err
		}
	}
	wait, err := q.SetNextTry(ctx, deliverygen.SetNextTryParams{
		WaitSeconds: seconds(delivery.Backoff(int(failures), u.RetryAfter)), Host: host})
	return app.Health{Failures: int(failures), NextTry: before.Add(secondsOf(wait)), Reason: u.Reason}, err
}

// Release implements app.Store.
func (s DeliveryStore) Release(ctx context.Context, l app.Lease) error {
	return s.qw().ReleaseLease(ctx, deliverygen.ReleaseLeaseParams{Grp: int64(l.Group), Width: int64(l.Width), Rng: int64(l.Range), Generation: l.Generation})
}

// Overview implements app.Store.
func (s DeliveryStore) Overview(ctx context.Context) (app.Overview, error) {
	before := time.Now()
	q := s.q()
	w, err := width(ctx, q)
	if err != nil {
		return app.Overview{}, err
	}
	ov := app.Overview{Width: w, Positions: map[[2]int]int64{}, Detached: map[string]map[int]int64{}, Leased: map[[2]int]bool{}}
	pos, err := q.AllPositions(ctx)
	if err != nil {
		return ov, err
	}
	for _, p := range pos {
		ov.Positions[[2]int{int(p.Grp), int(p.Partition)}] = p.Position
	}
	det, err := q.AllDetached(ctx)
	if err != nil {
		return ov, err
	}
	for _, d := range det {
		if ov.Detached[d.Host] == nil {
			ov.Detached[d.Host] = map[int]int64{}
		}
		ov.Detached[d.Host][int(d.Partition)] = d.Position
	}
	leases, err := q.LiveLeases(ctx, int64(w))
	if err != nil {
		return ov, err
	}
	for _, l := range leases {
		ov.Leased[[2]int{int(l.Grp), int(l.Rng)}] = true
	}
	if ov.Known, err = q.KnownHosts(ctx); err != nil {
		return ov, err
	}
	ov.Health, err = s.health(ctx, before)
	return ov, err
}

// Unwell implements app.Store.
func (s DeliveryStore) Unwell(ctx context.Context, host string, u app.Unwell) (app.Health, error) {
	before := time.Now()
	var h app.Health
	err := s.inTx(ctx, func(q *deliverygen.Queries) error {
		var err error
		h, err = unwell(ctx, q, host, u, before)
		return err
	})
	return h, err
}

// Probe implements app.Store.
func (s DeliveryStore) Probe(ctx context.Context, host string, hold time.Duration) (bool, error) {
	rows, err := s.qw().ClaimProbe(ctx, deliverygen.ClaimProbeParams{HoldSeconds: seconds(hold), Host: host})
	return len(rows) > 0, err
}

// Recovered implements app.Store.
func (s DeliveryStore) Recovered(ctx context.Context, host string) error {
	return s.inTx(ctx, func(q *deliverygen.Queries) error {
		if err := q.Recover(ctx, host); err != nil {
			return err
		}
		return q.OthersThrough(ctx, host)
	})
}

// Took implements app.Store.
func (s DeliveryStore) Took(ctx context.Context, hosts []string) error {
	return s.inTx(ctx, func(q *deliverygen.Queries) error {
		for _, host := range hosts {
			if err := q.Took(ctx, host); err != nil {
				return err
			}
		}
		return nil
	})
}

// Due implements app.Store.
func (s DeliveryStore) Due(ctx context.Context, limit int, hold time.Duration) ([]app.Reservation, error) {
	token := rand.Text()
	rows, err := s.qw().DueReservations(ctx, deliverygen.DueReservationsParams{Token: token, HoldSeconds: seconds(hold), Max: int64(limit)})
	out := make([]app.Reservation, 0, len(rows))
	for _, r := range rows {
		out = append(out, app.Reservation{Host: r.Host, Record: app.Ref{Partition: int(r.Partition), Position: r.Position},
			Form: delivery.Form(r.Form), Token: token})
	}
	return out, err
}

// Finish implements app.Store.
func (s DeliveryStore) Finish(ctx context.Context, r app.Reservation, g *app.GivenUp) error {
	return s.inTx(ctx, func(q *deliverygen.Queries) error {
		if err := q.FinishReservation(ctx, deliverygen.FinishReservationParams{Host: r.Host,
			Partition: int64(r.Record.Partition), Position: r.Record.Position, Token: r.Token}); err != nil {
			return err
		}
		if g == nil {
			return nil
		}
		return givenUp(ctx, q, []app.GivenUp{*g})
	})
}

// Postpone implements app.Store.
func (s DeliveryStore) Postpone(ctx context.Context, r app.Reservation, d time.Duration) error {
	return s.qw().PostponeReservation(ctx, deliverygen.PostponeReservationParams{WaitSeconds: seconds(d), Host: r.Host,
		Partition: int64(r.Record.Partition), Position: r.Record.Position, Token: r.Token})
}

// Floors implements app.Store.
func (s DeliveryStore) Floors(ctx context.Context, groups int) (map[int]int64, error) {
	q := s.q()
	floors := map[int]int64{}
	gs, err := q.GroupFloors(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range gs {
		if g.Members >= int64(groups) {
			floors[int(g.Partition)] = g.Position
		}
	}
	lower := func(part int64, at int64) {
		if f, ok := floors[int(part)]; ok && at < f {
			floors[int(part)] = at
		}
	}
	ds, err := q.DetachedFloors(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		lower(d.Partition, d.Position)
	}
	rs, err := q.ReservationFloors(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rs {
		lower(r.Partition, r.Position)
	}
	return floors, nil
}

// Forget implements app.Store.
func (s DeliveryStore) Forget(ctx context.Context, host string) error {
	return s.inTx(ctx, func(q *deliverygen.Queries) error {
		return errors.Join(q.ForgetDetached(ctx, host), q.ForgetJoined(ctx, host), q.ForgetExceptions(ctx, host), q.ForgetFailing(ctx, host), q.ForgetReceiver(ctx, host),
			q.ForgetReservations(ctx, host), q.ForgetGivenUp(ctx, host), q.ForgetRecentGivenUp(ctx, host))
	})
}

// Report implements app.Store.
func (s DeliveryStore) Report(ctx context.Context, host string) (app.Report, error) {
	q := s.q()
	rep := app.Report{Counts: map[app.Reason]int64{}}
	counts, err := q.GivenUpCounts(ctx, host)
	if err != nil {
		return rep, err
	}
	for _, c := range counts {
		rep.Counts[app.Reason(c.Reason)] = c.Total
	}
	recent, err := q.RecentGivenUp(ctx, host)
	if err != nil {
		return rep, err
	}
	for _, r := range recent {
		at, err := parseTime(r.GivenAt)
		if err != nil {
			return rep, err
		}
		rep.Recent = append(rep.Recent, app.Recent{Reason: app.Reason(r.Reason), Record: r.RecordID, Activity: r.Activity, Response: r.Response, At: at})
	}
	tries, err := q.LastTries(ctx, host)
	if err != nil {
		return rep, err
	}
	for _, r := range tries {
		for _, v := range []struct {
			text sql.NullString
			to   *time.Time
		}{{r.LastTakenAt, &rep.Taken}, {r.LastFailedAt, &rep.Failed}} {
			if !v.text.Valid {
				continue
			}
			if *v.to, err = parseTime(v.text.String); err != nil {
				return rep, err
			}
		}
		rep.Failure = r.LastFailure
	}
	return rep, nil
}
