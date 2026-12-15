// SPDX-License-Identifier: AGPL-3.0-only

// Package adminapi is the entrance of the admin API (ADR-0009, ADR-0001 §9): the one entrance of every
// operation, for the admin screen, the CLI and other programs. api/admin.yaml describes it.
package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	appadmin "github.com/mycroblog/relay/internal/app/admin"
	"github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/participation"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/kernel"
	domain "github.com/mycroblog/relay/internal/domain/participation"
)

// BaseURL is where the API is served.
const BaseURL = "/admin/api"

// The cookies. The session's is out of reach of scripts and of other sites; the ceremony's comes back with the
// redirect of an OIDC provider or a participant's server, so other sites may lead to it (ADR-0009 §5).
const (
	sessionCookie  = "relay_session"
	ceremonyCookie = "relay_ceremony"
)

// maxBody bounds a request's body.
const maxBody = 64 << 10

// API serves the admin API.
type API struct {
	Admin         *appadmin.Service
	Participation *participation.Service
	Intake        *intake.Service
	Delivery      *delivery.Admin
	Rotation      *appsig.Rotation
	// Sources are the modules' records of changes.
	Sources []appadmin.Source
	// Origin is the origin of the admin screen: a request that changes something with a cookie comes from it.
	Origin string
	// Screen is the path of the admin screen, where a login that went through another site ends.
	Screen string
	Logger *slog.Logger
}

var _ ServerInterface = (*API)(nil)

// public are the operations open to everyone: those of api/admin.yaml with `security: []`.
var public = map[string]bool{
	"GET " + BaseURL + "/login/methods":          true,
	"POST " + BaseURL + "/login/passkey/begin":   true,
	"POST " + BaseURL + "/login/passkey/finish":  true,
	"POST " + BaseURL + "/login/oidc/begin":      true,
	"GET " + BaseURL + "/login/oidc/callback":    true,
	"POST " + BaseURL + "/enroll/info":           true,
	"POST " + BaseURL + "/enroll/passkey/begin":  true,
	"POST " + BaseURL + "/enroll/passkey/finish": true,
	"POST " + BaseURL + "/server/login":          true,
	"POST " + BaseURL + "/server/login/domain":   true,
	"GET " + BaseURL + "/server/login/callback":  true,
}

// Register adds the API to the mux.
func (a *API) Register(mux *http.ServeMux) {
	HandlerWithOptions(a, StdHTTPServerOptions{
		BaseURL: BaseURL, BaseRouter: mux, Middlewares: []MiddlewareFunc{a.guard},
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeError(w, http.StatusBadRequest, "invalid", err.Error())
		},
	})
}

type principalKey struct{}

func principalOf(ctx context.Context) admin.Principal {
	p, _ := ctx.Value(principalKey{}).(admin.Principal)
	return p
}

// guard authenticates the request, and refuses one that changes something with a cookie from elsewhere.
func (a *API) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		token := ""
		if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			token = strings.TrimSpace(v)
		}
		session := ""
		if c, err := r.Cookie(sessionCookie); err == nil && token == "" {
			session = c.Value
		}
		open := public[r.Pattern]
		if token == "" && r.Method != http.MethodGet && !a.fromScreen(r) {
			writeError(w, http.StatusForbidden, "origin", "a change must come from the admin screen")
			return
		}
		ctx := r.Context()
		if token != "" || session != "" {
			p, err := a.Admin.Authenticate(ctx, session, token)
			switch {
			case err == nil:
				ctx = kernel.By(context.WithValue(ctx, principalKey{}, p), p.Who())
			case !errors.Is(err, appadmin.ErrUnauthenticated):
				a.fail(w, r, err)
				return
			case !open:
				a.fail(w, r, err)
				return
			}
		} else if !open {
			a.fail(w, r, appadmin.ErrUnauthenticated)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// fromScreen reports whether the browser says that the request comes from the relay's own origin (ADR-0009 §5).
func (a *API) fromScreen(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		return o == a.Origin
	}
	return r.Header.Get("Sec-Fetch-Site") == "same-origin"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	e := Error{Error: code}
	if message != "" {
		e.Message = &message
	}
	writeJSON(w, status, e)
}

// fail answers with the error: what the user can act on in words, anything else only as a failure.
func (a *API) fail(w http.ResponseWriter, r *http.Request, err error) {
	for _, m := range []struct {
		is     error
		status int
		code   string
	}{
		{appadmin.ErrUnauthenticated, http.StatusUnauthorized, "unauthenticated"},
		{appadmin.ErrCeremony, http.StatusUnauthorized, "ceremony"},
		{appadmin.ErrInvitation, http.StatusForbidden, "invitation"},
		{appadmin.ErrNotAdministrator, http.StatusForbidden, "not_administrator"},
		{appadmin.ErrNotParticipant, http.StatusForbidden, "not_participant"},
		{admin.ErrForbidden, http.StatusForbidden, "forbidden"},
		{appadmin.ErrProof, http.StatusConflict, "not_proved"},
		{appadmin.ErrLastOperator, http.StatusConflict, "last_operator"},
		{appadmin.ErrLastLogin, http.StatusConflict, "last_login"},
		{domain.ErrState, http.StatusConflict, "state"},
		{participation.ErrBlocked, http.StatusConflict, "blocked"},
		{appadmin.ErrNoOIDC, http.StatusNotFound, "no_oidc"},
		{appadmin.ErrNotFound, http.StatusNotFound, "not_found"},
		{participation.ErrUnknown, http.StatusNotFound, "not_found"},
		{appadmin.ErrInput, http.StatusBadRequest, "invalid"},
		{intake.ErrSettings, http.StatusBadRequest, "invalid"},
		{participation.ErrInput, http.StatusBadRequest, "invalid"},
		{delivery.ErrWidth, http.StatusBadRequest, "invalid"},
		{errBody, http.StatusBadRequest, "invalid"},
	} {
		if errors.Is(err, m.is) {
			writeError(w, m.status, m.code, err.Error())
			return
		}
	}
	if a.Logger != nil {
		a.Logger.ErrorContext(r.Context(), "admin API", "method", r.Method, "path", r.Pattern, "error", err)
	}
	writeError(w, http.StatusInternalServerError, "failure", "")
}

var errBody = errors.New("the body is not valid")

// body reads a JSON body into v.
func body(r *http.Request, v any) error {
	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/json" {
		return errors.Join(errBody, errors.New("want application/json"))
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.Join(errBody, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errors.Join(errBody, err)
	}
	return nil
}

func (a *API) setSession(w http.ResponseWriter, l appadmin.Login) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: l.Secret, Path: "/admin", Expires: l.Expires,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func (a *API) setCeremony(w http.ResponseWriter, secret string) {
	http.SetCookie(w, &http.Cookie{Name: ceremonyCookie, Value: secret, Path: BaseURL, MaxAge: int(admin.Ceremony / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

// ceremony returns the secret of the ceremony that the browser carries, and forgets it.
func (a *API) ceremony(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(ceremonyCookie)
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{Name: ceremonyCookie, Path: BaseURL, MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return c.Value
}

func (a *API) loggedIn(w http.ResponseWriter, l appadmin.Login) {
	a.setSession(w, l)
	writeJSON(w, http.StatusOK, meOf(a.Admin.MeOf(l.Who)))
}

func ptr[T any](v T) *T { return &v }

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func optTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func meOf(m appadmin.Me) Me {
	return Me{Kind: MeKind(m.Kind), Id: opt(m.ID), Name: m.Name, Host: opt(m.Host), Write: m.Write, Oidc: m.OIDC}
}
