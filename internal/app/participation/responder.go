// SPDX-License-Identifier: AGPL-3.0-only

package participation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
)

// The pace of the responses. Provisional until phase 9.
const (
	responseLease    = 2 * time.Minute // longer than a delivery's time limit
	responseIdle     = 5 * time.Second // how often the responder looks when nothing wakes it
	firstRetry       = 10 * time.Second
	lastRetry        = time.Hour
	responseLifetime = 7 * 24 * time.Hour // a response that has not gone through by then is given up
)

// Poster posts signed activities.
type Poster interface {
	Post(ctx context.Context, inbox string, body []byte) (*outbound.Response, error)
}

// Responder sends the reserved responses, in order per server (ADR-0006 §5).
type Responder struct {
	Store Store
	Post  Poster
	Now   func() time.Time
	Log   *slog.Logger
	// Changed tells that a participant changed: an Accept that is delivered starts the delivery to it. It may be
	// lost.
	Changed func()
}

// Run sends responses until ctx ends. wake tells it that one was reserved.
func (r *Responder) Run(ctx context.Context, wake <-chan struct{}) {
	t := time.NewTicker(responseIdle)
	defer t.Stop()
	for {
		for {
			sent, err := r.SendOne(ctx)
			if err != nil && ctx.Err() == nil {
				r.Log.ErrorContext(ctx, "sending a response", "error", err)
			}
			if !sent || err != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-t.C:
		}
	}
}

// SendOne sends the first response whose turn has come. sent is false when none has.
func (r *Responder) SendOne(ctx context.Context) (sent bool, err error) {
	res, found, err := r.Store.Claim(ctx, responseLease)
	if err != nil || !found {
		return false, err
	}
	rec, found, err := r.Store.Participant(ctx, res.Host)
	if err != nil {
		return true, err
	}
	if !found || res.Stale(rec.Participant) {
		return true, r.Store.Complete(ctx, res, false, "")
	}
	log := r.Log.With("host", res.Host, "kind", res.Kind, "attempt", res.Attempts)
	answer, err := r.Post.Post(ctx, res.Inbox, res.Body)
	switch {
	case err == nil && answer.Status/100 == 2:
		log.InfoContext(ctx, "response delivered", "status", answer.Status)
		err := r.Store.Complete(ctx, res, true, "")
		if err == nil && r.Changed != nil {
			r.Changed()
		}
		return true, err
	case err == nil && !transient(answer.Status):
		// A refusal that will not change: this response is given up; the next one goes.
		why := fmt.Sprintf("%s refused with %d: %s", res.Kind, answer.Status, answer.Snippet())
		log.WarnContext(ctx, "response refused", "status", answer.Status)
		return true, r.Store.Complete(ctx, res, false, why)
	}
	why := ""
	var after time.Duration
	if err != nil {
		why = fmt.Sprintf("%s failed: %v", res.Kind, err)
		if errors.Is(err, outbound.ErrForbidden) {
			log.WarnContext(ctx, "response refused by the outbound checks", "error", err)
			return true, r.Store.Complete(ctx, res, false, why)
		}
	} else {
		why = fmt.Sprintf("%s answered %d", res.Kind, answer.Status)
		after = min(answer.RetryAfter(r.Now()), lastRetry)
	}
	if r.Now().Sub(res.Created) > responseLifetime {
		log.WarnContext(ctx, "response given up", "reason", why)
		return true, r.Store.Complete(ctx, res, false, "given up: "+why)
	}
	delay := max(after, backoff(res.Attempts))
	log.InfoContext(ctx, "response to be retried", "reason", why, "after", delay.String())
	return true, r.Store.Retry(ctx, res, delay, why)
}

// transient reports whether an answer may change if the request is sent again (behavior §5.3).
func transient(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func backoff(attempts int) time.Duration {
	d := firstRetry
	for i := 1; i < attempts && d < lastRetry; i++ {
		d *= 2
	}
	return min(d, lastRetry)
}
