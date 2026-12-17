// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/domain/delivery"
)

// The pace of the reservations.
const (
	ReserveIdle  = 5 * time.Second // how often the reservations are looked at
	ReserveBatch = 64
	// ReserveWait is how long a reservation to a participant that does not take the delivery now waits before it
	// is looked at again.
	ReserveWait = time.Minute
)

// Reserver sends the timed reservations when their time comes (ADR-0004 §7), out of the order of the group.
type Reserver struct {
	Worker *Worker
}

// Run sends reservations until ctx ends or stop is closed.
func (r *Reserver) Run(ctx context.Context, stop <-chan struct{}) {
	// What is being sent has a while to end, and what came of it is kept after that too.
	sending, cut := context.WithCancel(ctx)
	defer cut()
	go func() {
		select {
		case <-sending.Done():
			return
		case <-stop:
		}
		select {
		case <-sending.Done():
		case <-time.After(StopGrace):
			cut()
		}
	}()
	t := time.NewTicker(ReserveIdle)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		default:
		}
		n, err := r.once(ctx, sending)
		if err != nil && ctx.Err() == nil {
			r.Worker.Logger.ErrorContext(ctx, "sending reservations", "error", err)
		}
		if err == nil && n == ReserveBatch {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-t.C:
		}
	}
}

// Once sends the reservations whose time has come, a batch of them, and returns how many it took.
func (r *Reserver) Once(ctx context.Context) (int, error) { return r.once(ctx, ctx) }

// once sends as long as sending goes on, and keeps what came of it in ctx.
func (r *Reserver) once(ctx, sending context.Context) (int, error) {
	w := r.Worker
	w.init()
	rs, err := w.Store.Due(ctx, ReserveBatch, SendTimeout+Margin)
	if err != nil || len(rs) == 0 {
		return 0, err
	}
	ts, err := w.Targets(ctx)
	if err != nil {
		return len(rs), err
	}
	b := &bodies{relay: w.Relay}
	var wg sync.WaitGroup
	errs := make(chan error, len(rs))
	for _, res := range rs {
		wg.Go(func() {
			if err := r.send(ctx, sending, ts, res, b); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	w.took(ctx)
	close(errs)
	return len(rs), <-errs
}

func (r *Reserver) send(ctx, sending context.Context, ts Targets, res Reservation, b *bodies) error {
	w := r.Worker
	t, ok := ts[res.Host]
	switch {
	case !ok || !t.Member():
		return w.Store.Finish(ctx, res, nil) // it left: nothing to send
	case !t.Sending:
		return w.Store.Postpone(ctx, res, ReserveWait)
	}
	recs, err := w.Log.Read(ctx, res.Record.Partition, res.Record.Position-1, 1)
	if err != nil {
		return err
	}
	if len(recs) == 0 || recs[0].Position != res.Record.Position {
		return w.Store.Finish(ctx, res, &GivenUp{Host: res.Host, Reason: Expired, Count: 1})
	}
	until := w.now().Add(SendTimeout + 2*Margin)
	j := &job{rec: &recs[0], choice: delivery.Choice{Form: res.Form}}
	u := w.sender.one(sending, w.sender.aside, func() time.Time { return until }, t, j, b, nil)
	switch {
	case u != nil:
		u.Records = nil // it is not given up for failing, but when it is too old
		h, err := w.Store.Unwell(ctx, res.Host, *u)
		if err != nil {
			return err
		}
		w.Metrics.sent(res.Form, "unwell")
		return w.Store.Postpone(ctx, res, max(h.NextTry.Sub(w.now()), delivery.MinBackoff))
	case j.status == delivered:
		w.Metrics.sent(res.Form, "delivered")
		return w.Store.Finish(ctx, res, nil)
	case j.status == refused:
		w.Metrics.sent(res.Form, "refused")
		w.Metrics.givenUp(Refused, 1)
		return w.Store.Finish(ctx, res, &GivenUp{Host: res.Host, Reason: Refused, Count: 1, Record: j.rec.ID,
			Activity: j.rec.Activity, Response: j.response})
	}
	return w.Store.Postpone(ctx, res, delivery.MinBackoff) // not sent: ctx ended
}
