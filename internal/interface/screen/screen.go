// SPDX-License-Identifier: AGPL-3.0-only

// Package screen serves the admin screen (ADR-0009 §5): a single page application, from the same origin as the
// admin API.
package screen

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Path is where the screen is served.
const Path = "/admin"

// policy lets the screen load only what the relay serves, and talk only to the relay.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// notBuilt is served when the binary was built without the screen (ADR-0014).
const notBuilt = `<!DOCTYPE html>
<html lang="en"><meta charset="utf-8"><title>relay</title>
<p>The admin screen is not built into this binary. Build it with <code>task build</code>.</p>
<p lang="ja">このバイナリには管理画面が含まれていません。<code>task build</code> でビルドしてください。</p>
`

// Register serves the built screen of dist under Path. A path that is no file is a page of the screen, which
// index.html shows.
func Register(mux *http.ServeMux, dist fs.FS) {
	mux.Handle("GET "+Path, http.RedirectHandler(Path+"/", http.StatusPermanentRedirect))
	// What the admin API does not know is an error, not a page.
	mux.HandleFunc(Path+"/api/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found"}` + "\n"))
	})
	mux.HandleFunc(Path+"/", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.Set("Content-Security-Policy", policy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		name := strings.TrimPrefix(path.Clean(r.URL.Path), Path+"/")
		if strings.HasPrefix(name, "assets/") {
			if st, err := fs.Stat(dist, name); err != nil || st.IsDir() {
				http.NotFound(w, r)
				return
			}
			// The names of the assets hold a hash of their content.
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
			http.ServeFileFS(w, r, dist, name) //nolint:gosec // G703: an fs.FS takes no path that leaves it
			return
		}
		h.Set("Cache-Control", "no-cache")
		index, err := fs.ReadFile(dist, "index.html")
		switch {
		case errors.Is(err, fs.ErrNotExist):
			h.Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(notBuilt))
		case err != nil:
			http.Error(w, "internal error", http.StatusInternalServerError)
		default:
			h.Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(index)
		}
	})
}
