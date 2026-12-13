// SPDX-License-Identifier: AGPL-3.0-only

package activitypub

import (
	"log/slog"
	"net/http"

	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/participation"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// Handler serves the ActivityPub entrance.
type Handler struct {
	Host          string
	Version       string
	Keys          func() signature.RelayKeys
	Participation *participation.Service
	Intake        *intake.Service
	Verify        *appsig.Keys
	Limits        limits.Limiter
	Log           *slog.Logger
}

// Register adds the handler's routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /actor", h.actor)
	mux.HandleFunc("POST /inbox", h.inbox)
	mux.HandleFunc("GET /followers", h.collection(func(r *http.Request) (int64, error) { return h.Participation.Store.Followers(r.Context()) }))
	mux.HandleFunc("GET /following", h.collection(func(r *http.Request) (int64, error) { return h.Participation.Store.Following(r.Context()) }))
	mux.HandleFunc("GET /outbox", h.collection(func(*http.Request) (int64, error) { return 0, nil }))
	mux.HandleFunc("GET /.well-known/webfinger", h.webfinger)
	mux.HandleFunc("GET /.well-known/nodeinfo", h.nodeinfoLinks)
	mux.HandleFunc("GET /nodeinfo/2.0", h.nodeinfo("2.0"))
	mux.HandleFunc("GET /nodeinfo/2.1", h.nodeinfo("2.1"))
}

// fail answers an error of the relay itself, and logs it.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	h.Log.ErrorContext(r.Context(), "serving", "path", r.URL.Path, "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
