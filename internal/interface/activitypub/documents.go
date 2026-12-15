// SPDX-License-Identifier: AGPL-3.0-only

// Package activitypub is the relay's entrance for other servers: its actor, WebFinger, nodeinfo, and the inbox
// (ADR-0006 §1).
package activitypub

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"strings"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// The names that the relay goes by (ADR-0006 §1).
const (
	Username     = "relay"
	SoftwareName = "mycroblog-relay"
)

const activityJSON = "application/activity+json"

func (h *Handler) url(path string) string { return "https://" + h.Host + path }

// Actor is the relay's actor URI.
func (h *Handler) Actor() string { return h.url("/actor") }

// Inbox is the one URL that is both the actor's inbox and the shared inbox, and that participants register
// (ADR-0006 §1).
func (h *Handler) Inbox() string { return h.url("/inbox") }

func (h *Handler) actor(w http.ResponseWriter, r *http.Request) {
	doc, err := h.ActorDocument(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, activityJSON, doc)
}

// ActorDocument is the relay's actor as it is served, with the key in use: the only one it publishes
// (ADR-0005 §5).
func (h *Handler) ActorDocument(ctx context.Context) (map[string]any, error) {
	s, err := h.Participation.Store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	k := h.Keys().Current()
	pem, err := signature.PublicKeyPEM(&k.Key.PublicKey)
	if err != nil {
		return nil, err
	}
	name := s.DisplayName
	if name == "" {
		name = h.Host
	}
	a := h.Actor()
	return map[string]any{
		"@context":          []string{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"},
		"id":                a,
		"type":              "Application",
		"preferredUsername": Username,
		"name":              name,
		// The summary is plain text in the settings, and HTML in an actor.
		"summary":   strings.ReplaceAll(html.EscapeString(s.Summary), "\n", "<br>"),
		"url":       h.url("/"),
		"inbox":     h.Inbox(),
		"outbox":    h.url("/outbox"),
		"followers": h.url("/followers"),
		"following": h.url("/following"),
		"endpoints": map[string]string{"sharedInbox": h.Inbox()},
		"publicKey": map[string]string{"id": k.KeyID, "owner": a, "publicKeyPem": pem},
	}, nil
}

// collection answers the followers, following and outbox: their size only (ADR-0006 §1).
func (h *Handler) collection(count func(*http.Request) (int64, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n, err := count(r)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		writeJSON(w, activityJSON, map[string]any{
			"@context": "https://www.w3.org/ns/activitystreams", "id": h.url(r.URL.Path), "type": "OrderedCollection", "totalItems": n,
		})
	}
}

func (h *Handler) webfinger(w http.ResponseWriter, r *http.Request) {
	resource := r.URL.Query().Get("resource")
	if !strings.EqualFold(resource, "acct:"+Username+"@"+h.Host) && resource != h.Actor() {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, "application/jrd+json", map[string]any{
		"subject": "acct:" + Username + "@" + h.Host,
		"aliases": []string{h.Actor()},
		"links":   []map[string]string{{"rel": "self", "type": activityJSON, "href": h.Actor()}},
	})
}

func (h *Handler) nodeinfoLinks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, "application/json", map[string]any{"links": []map[string]string{
		{"rel": "http://nodeinfo.diaspora.software/ns/schema/2.0", "href": h.url("/nodeinfo/2.0")},
		{"rel": "http://nodeinfo.diaspora.software/ns/schema/2.1", "href": h.url("/nodeinfo/2.1")},
	}})
}

func (h *Handler) nodeinfo(version string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		software := map[string]string{"name": SoftwareName, "version": h.Version}
		if version == "2.1" {
			software["repository"] = "https://github.com/mycroblog/relay"
		}
		writeJSON(w, `application/json; profile="http://nodeinfo.diaspora.software/ns/schema/`+version+`#"`, map[string]any{
			"version":           version,
			"software":          software,
			"protocols":         []string{"activitypub"},
			"services":          map[string][]string{"inbound": {}, "outbound": {}},
			"openRegistrations": false, // the relay has no users
			"usage":             map[string]any{"users": map[string]int{}},
			"metadata":          map[string]any{},
		})
	}
}

func writeJSON(w http.ResponseWriter, contentType string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(b)
}
