// SPDX-License-Identifier: AGPL-3.0-only

package activitypub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/participation"
	appsig "github.com/mycroblog/relay/internal/app/signature"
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

// refusal is an answer that is not a success: the status, and a short reason in plain text.
type refusal struct {
	status int
	reason string
	err    error // for the log
}

func refuse(status int, reason string, err error) *refusal { return &refusal{status, reason, err} }

func (h *Handler) inbox(w http.ResponseWriter, r *http.Request) {
	if ref := h.receive(r); ref != nil {
		log := h.Log.InfoContext
		if ref.status >= 500 {
			log = h.Log.ErrorContext
		}
		log(r.Context(), "inbox refused", "status", ref.status, "reason", ref.reason, "error", ref.err)
		http.Error(w, ref.reason, ref.status)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *Handler) receive(r *http.Request) *refusal {
	ctx := r.Context()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxActivity+1))
	if err != nil {
		return refuse(http.StatusBadRequest, "the body cannot be read", err)
	}
	if len(body) > maxActivity {
		return refuse(http.StatusRequestEntityTooLarge, "the activity is too large", nil)
	}
	var a activity
	if err := json.Unmarshal(body, &a); err != nil {
		return refuse(http.StatusBadRequest, "not a JSON object", err)
	}
	actor := participation.URI(a.Actor)
	host := participation.Host(actor)
	if a.ID == "" || a.Type == "" || host == "" {
		return refuse(http.StatusBadRequest, "an activity needs an id, a type and an https actor", nil)
	}

	// Refuse what may not come before any key is fetched (FR-306).
	blocked, err := h.Participation.Blocked(ctx, host)
	if err != nil {
		return refuse(http.StatusServiceUnavailable, "try again later", err)
	}
	if blocked {
		return refuse(http.StatusForbidden, "the domain is blocked", nil)
	}
	var permit appsig.Permit
	switch a.Type {
	case "Follow", "Undo":
		permit = h.permit(host)
	default:
		rec, found, err := h.Participation.Store.Participant(ctx, host)
		if err != nil {
			return refuse(http.StatusServiceUnavailable, "try again later", err)
		}
		if !found || rec.Approval != domain.Accepted {
			return refuse(http.StatusForbidden, "the server does not take part in the relay", nil)
		}
		permit = h.permit(host) // a participant's keys may be fetched
	}

	v, err := h.Verify.VerifyRequest(ctx, signature.Request{
		Method: r.Method, Target: r.URL.RequestURI(), Host: h.Host, Header: r.Header, Body: body,
	}, permit)
	if err != nil {
		return verifyRefusal(err)
	}
	if err := appsig.CheckSigner(v, actor); err != nil {
		return refuse(http.StatusUnauthorized, "signed by another host", err)
	}

	switch a.Type {
	case "Follow":
		return h.follow(ctx, actor, body)
	case "Undo":
		var inner activity
		_ = json.Unmarshal(a.Object, &inner)
		if inner.Type == "Follow" || inner.Type == "" {
			if err := h.Participation.Undo(ctx, actor, participation.URI(a.Object)); err != nil {
				return refuse(http.StatusServiceUnavailable, "try again later", err)
			}
		}
	case "Accept", "Reject":
		if err := h.Participation.FollowBackAnswered(ctx, actor, participation.URI(a.Object), a.Type == "Accept"); err != nil {
			return refuse(http.StatusServiceUnavailable, "try again later", err)
		}
	}
	// The other activities of participants are the intake's (phase 4).
	return nil
}

func (h *Handler) follow(ctx context.Context, actor string, body []byte) *refusal {
	f, err := participation.FollowFrom(body)
	if err != nil {
		return refuse(http.StatusBadRequest, "not a Follow", err)
	}
	_, err = h.Participation.Follow(ctx, actor, f)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, participation.ErrBlocked):
		return refuse(http.StatusForbidden, "the domain is blocked", err)
	case errors.Is(err, domain.ErrNotServer), errors.Is(err, domain.ErrTarget), errors.Is(err, domain.ErrNoInbox),
		errors.Is(err, domain.ErrDocument), errors.Is(err, outbound.ErrDocument):
		return refuse(http.StatusUnprocessableEntity, "only a server's actor may join, with a Follow of as:Public or of the relay", err)
	case errors.Is(err, outbound.ErrForbidden):
		return refuse(http.StatusUnprocessableEntity, "the actor cannot be reached", err)
	}
	// The actor could not be fetched, or the database failed: the server sends the Follow again.
	return refuse(http.StatusServiceUnavailable, "try again later", err)
}

// permit lets the key of a host be fetched within the limits (ADR-0005 §2).
func (h *Handler) permit(host string) appsig.Permit {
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
		return refuse(http.StatusUnauthorized, "the key cannot be had now", err)
	case errors.Is(err, signature.ErrUnsigned), errors.Is(err, signature.ErrMalformed), errors.Is(err, signature.ErrCoverage),
		errors.Is(err, signature.ErrTime), errors.Is(err, signature.ErrDigest), errors.Is(err, signature.ErrAlgorithm),
		errors.Is(err, signature.ErrMismatch), errors.Is(err, signature.ErrKey), errors.Is(err, signature.ErrNoKey):
		return refuse(http.StatusUnauthorized, "the signature does not hold", err)
	case errors.Is(err, outbound.ErrStatus), errors.Is(err, outbound.ErrDocument), errors.Is(err, outbound.ErrForbidden):
		return refuse(http.StatusUnauthorized, "the key cannot be had", err)
	}
	return refuse(http.StatusServiceUnavailable, "try again later", err)
}
