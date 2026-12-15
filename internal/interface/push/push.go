// SPDX-License-Identifier: AGPL-3.0-only

// Package push is the entrance by which requests start the delivery, for where a process has the CPU only while it
// answers a request (project/architecture/behavior.md §9). Pub/Sub brings the records of the inlet and the wake-ups,
// and Cloud Scheduler calls the patrol. It is open only when the callers can be told (ADR-0013 §1).
package push

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mycroblog/relay/internal/app/recordlog"
)

// The paths of the entrance.
const (
	RecordsPath = "/push/records"
	WakePath    = "/push/wake"
	PatrolPath  = "/push/patrol"
)

// maxBody is the largest request: a record in base64, and what Pub/Sub tells of it.
const maxBody = recordlog.MaxEncoded/3*4 + 64<<10

// Handler answers the calls.
type Handler struct {
	// Verify checks the token of a caller.
	Verify func(ctx context.Context, token string) error
	// Record moves a record of the inlet to the log; nil when there is no inlet.
	Record func(ctx context.Context, a recordlog.Arrival) error
	// Work does what waits to be done, for as long as a request may take.
	Work func(ctx context.Context) error
	// Patrol does what is done now and then, and then what Work does.
	Patrol func(ctx context.Context) error
	Log    *slog.Logger
}

// Register adds the entrance to the mux.
func (h *Handler) Register(mux *http.ServeMux) {
	if h.Record != nil {
		mux.HandleFunc("POST "+RecordsPath, h.guard(func(ctx context.Context, body []byte) error {
			a, err := parse(body)
			if err != nil {
				return err
			}
			return h.Record(ctx, a)
		}))
	}
	mux.HandleFunc("POST "+WakePath, h.guard(func(ctx context.Context, _ []byte) error { return h.Work(ctx) }))
	mux.HandleFunc("POST "+PatrolPath, h.guard(func(ctx context.Context, _ []byte) error { return h.Patrol(ctx) }))
}

var errMalformed = errors.New("not a message of Pub/Sub")

// parse reads a message as Pub/Sub brings it.
func parse(body []byte) (recordlog.Arrival, error) {
	var p struct {
		Message struct {
			Data        []byte    `json:"data"`
			PublishTime time.Time `json:"publishTime"`
		} `json:"message"`
		Subscription string `json:"subscription"`
	}
	if err := json.Unmarshal(body, &p); err != nil || p.Subscription == "" {
		return recordlog.Arrival{}, errMalformed
	}
	return recordlog.Arrival{Data: p.Message.Data, Sent: p.Message.PublishTime}, nil
}

// guard lets in who may call. The answer to anything but a success makes the caller try again.
func (h *Handler) guard(f func(ctx context.Context, body []byte) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			http.Error(w, "a token is needed", http.StatusUnauthorized)
			return
		}
		if err := h.Verify(r.Context(), token); err != nil {
			h.Log.WarnContext(r.Context(), "a caller of the push entrance was refused", "path", r.URL.Path, "error", err)
			http.Error(w, "the caller is not allowed", http.StatusForbidden)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			http.Error(w, "the request cannot be read", http.StatusBadRequest)
			return
		}
		// The work goes on past the time that the other entrances have.
		c := http.NewResponseController(w)
		_ = c.SetReadDeadline(time.Time{})
		_ = c.SetWriteDeadline(time.Time{})
		switch err := f(r.Context(), body); {
		case errors.Is(err, errMalformed):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case err != nil:
			h.Log.ErrorContext(r.Context(), "working for a call", "path", r.URL.Path, "error", err)
			http.Error(w, "try again", http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
