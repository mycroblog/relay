// SPDX-License-Identifier: AGPL-3.0-only

package activitypub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/participation"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	intakedomain "github.com/mycroblog/relay/internal/domain/intake"
	domain "github.com/mycroblog/relay/internal/domain/participation"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// The limits of the inbox. Provisional until phase 9.
const (
	maxActivity = 1 << 20 // the largest activity taken
)

// The fetches of keys that the senders of Follow and Undo may cause, per host and over all (ADR-0005 §2).
var (
	keyFetchesPerHost = limits.Rate{Burst: 10, Every: 6 * time.Second}
	keyFetchesAll     = limits.Rate{Burst: 100, Every: 100 * time.Millisecond}
)

// activity is what the inbox reads of an activity before anything else.
type activity struct {
	ID     string          `json:"id"`
	Type   string          `json:"type"`
	Actor  json.RawMessage `json:"actor"`
	Object json.RawMessage `json:"object"`
}

// RetryLater is the Retry-After of a refusal with 503 that has no time of its own (ADR-0011 §4). Provisional until
// phase 9.
const RetryLater = 30 * time.Second

// refusal is an answer that is not a success: the status, a short reason in plain text, and a name of the reason
// for the metrics.
type refusal struct {
	status int
	reason string
	name   string
	err    error         // for the log
	retry  time.Duration // the Retry-After of a 503
}

func refuse(status int, name, reason string, err error) *refusal {
	r := &refusal{status: status, name: name, reason: reason, err: err}
	if status == http.StatusServiceUnavailable {
		r.retry = RetryLater
	}
	return r
}

// unavailable is the refusal of what may be taken later: the state or the log could not be reached.
func unavailable(err error) *refusal {
	return refuse(http.StatusServiceUnavailable, "unavailable", "try again later", err)
}

func (h *Handler) inbox(w http.ResponseWriter, r *http.Request) {
	if ref, host := h.receive(r); ref != nil {
		log := h.Log.InfoContext
		if ref.status >= 500 {
			log = h.Log.ErrorContext
		}
		log(r.Context(), "inbox refused", "host", host, "status", ref.status, "reason", ref.reason, "error", ref.err)
		if ref.name != "" && ref.name != "malformed" && ref.name != "busy" && ref.name != "full" {
			h.Intake.Metrics.Count(r.Context(), "refused", ref.name) // the intake counts its own
		}
		if ref.retry > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(ref.retry.Seconds())))
		}
		http.Error(w, ref.reason, ref.status)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// receive judges a request to the inbox, and returns its refusal or nil, with the host of its actor when it was read.
func (h *Handler) receive(r *http.Request) (ref *refusal, host string) {
	ctx := r.Context()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxActivity+1))
	if err != nil {
		return refuse(http.StatusBadRequest, "malformed", "the body cannot be read", err), host
	}
	if len(body) > maxActivity {
		return refuse(http.StatusRequestEntityTooLarge, "too-large", "the activity is too large", nil), host
	}
	var a activity
	if err := json.Unmarshal(body, &a); err != nil {
		return refuse(http.StatusBadRequest, "malformed", "not a JSON object", err), host
	}
	actor := participation.URI(a.Actor)
	host = participation.Host(actor)
	if a.ID == "" || a.Type == "" || host == "" {
		return refuse(http.StatusBadRequest, "malformed", "an activity needs an id, a type and an https actor", nil), host
	}

	// Refuse what may not come before any key is fetched (FR-306).
	blocked, err := h.Participation.Blocked(ctx, host)
	if err != nil {
		return unavailable(err), host
	}
	if blocked {
		return refuse(http.StatusForbidden, "blocked", "the domain is blocked", nil), host
	}
	rec, found, err := h.Participation.Store.Participant(ctx, host)
	if err != nil {
		return unavailable(err), host
	}
	joined := found && rec.Approval == domain.Accepted
	var inner activity
	_ = json.Unmarshal(a.Object, &inner)
	object := participation.URI(a.Object)
	// What the participation module answers: joining and leaving, and the answer to the relay's follow-back.
	membership := a.Type == "Follow" || a.Type == "Accept" || a.Type == "Reject" ||
		a.Type == "Undo" && (inner.Type == "Follow" || !joined || (found && object == rec.FollowID))
	if !membership && !joined {
		return refuse(http.StatusForbidden, "not-participant", "the server does not take part in the relay", nil), host
	}

	v, err := h.Verify.VerifyRequest(ctx, signature.Request{
		Method: r.Method, Target: r.URL.RequestURI(), Host: h.Host, Header: r.Header, Body: body,
	}, h.Permit(host))
	if err != nil {
		return verifyRefusal(err), host
	}
	if err := appsig.CheckSigner(v, actor); err != nil {
		return refuse(http.StatusUnauthorized, "signer", "signed by another host", err), host
	}

	switch {
	case a.Type == "Follow":
		return h.follow(ctx, actor, body), host
	case a.Type == "Undo" && membership:
		if inner.Type == "Follow" || inner.Type == "" {
			if err := h.Participation.Undo(ctx, actor, object); err != nil {
				return unavailable(err), host
			}
		}
		return nil, host
	case a.Type == "Accept", a.Type == "Reject":
		if err := h.Participation.FollowBackAnswered(ctx, actor, object, a.Type == "Accept"); err != nil {
			return unavailable(err), host
		}
		return nil, host
	}
	// The signer is the author, or the server's own actor (ADR-0005 §1).
	if v.Owner != actor && v.Owner != rec.Actor {
		return refuse(http.StatusUnauthorized, "signer", "signed by neither the actor nor the server", nil), host
	}
	return h.take(ctx, body, rec.Host, rec.Actor), host
}

// take hands an activity of a participant to the intake (ADR-0011).
func (h *Handler) take(ctx context.Context, body []byte, host, serverActor string) *refusal {
	_, err := h.Intake.Take(ctx, body, intakedomain.Sender{Host: host, ServerActor: serverActor})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, intakedomain.ErrMalformed):
		return refuse(http.StatusBadRequest, "malformed", "the activity is malformed", err)
	case errors.Is(err, intake.ErrBusy):
		r := refuse(http.StatusServiceUnavailable, "busy", "the same activity is being taken; try again later", err)
		r.retry = intake.RetryBusy
		return r
	case errors.Is(err, intake.ErrFull):
		r := refuse(http.StatusServiceUnavailable, "full", "the relay is full; try again later", err)
		r.retry = intake.RetryFull
		return r
	}
	return unavailable(err)
}

func (h *Handler) follow(ctx context.Context, actor string, body []byte) *refusal {
	f, err := participation.FollowFrom(body)
	if err != nil {
		return refuse(http.StatusBadRequest, "malformed", "not a Follow", err)
	}
	_, err = h.Participation.Follow(ctx, actor, f)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, participation.ErrBlocked):
		return refuse(http.StatusForbidden, "blocked", "the domain is blocked", err)
	case errors.Is(err, domain.ErrNotServer), errors.Is(err, domain.ErrTarget), errors.Is(err, domain.ErrNoInbox),
		errors.Is(err, domain.ErrDocument), errors.Is(err, outbound.ErrDocument):
		return refuse(http.StatusUnprocessableEntity, "not-server", "only a server's actor may join, with a Follow of as:Public or of the relay", err)
	case errors.Is(err, outbound.ErrForbidden):
		return refuse(http.StatusUnprocessableEntity, "not-server", "the actor cannot be reached", err)
	}
	// The actor could not be fetched, or the database failed: the server sends the Follow again.
	return unavailable(err)
}

// Permit lets the keys of a host be fetched within the limits (ADR-0005 §2). The intake uses it for the keys of
// the authors' signatures.
func (h *Handler) Permit(host string) appsig.Permit {
	return func(ctx context.Context, _ string) error {
		for _, l := range []struct {
			key  string
			rate limits.Rate
		}{{"key-fetch:" + host, keyFetchesPerHost}, {"key-fetch", keyFetchesAll}} {
			ok, err := h.Limits.Allow(ctx, l.key, l.rate)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("over the limit of %s", l.key)
			}
		}
		return nil
	}
}

func verifyRefusal(err error) *refusal {
	switch {
	case errors.Is(err, appsig.ErrUnknownKey):
		// The key may be fetched later, within the limits (ADR-0011 §4).
		return refuse(http.StatusServiceUnavailable, "key-unavailable", "the key cannot be had now; try again later", err)
	case errors.Is(err, signature.ErrUnsigned), errors.Is(err, signature.ErrMalformed), errors.Is(err, signature.ErrCoverage),
		errors.Is(err, signature.ErrTime), errors.Is(err, signature.ErrDigest), errors.Is(err, signature.ErrAlgorithm),
		errors.Is(err, signature.ErrMismatch), errors.Is(err, signature.ErrKey), errors.Is(err, signature.ErrNoKey):
		return refuse(http.StatusUnauthorized, "signature", "the signature does not hold", err)
	case errors.Is(err, outbound.ErrStatus), errors.Is(err, outbound.ErrDocument), errors.Is(err, outbound.ErrForbidden):
		// The key is gone, or is not a key (ADR-0011 §4).
		return refuse(http.StatusUnauthorized, "signature", "the key cannot be had", err)
	}
	return unavailable(err)
}
