// SPDX-License-Identifier: AGPL-3.0-only

package screen_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mycroblog/relay/internal/interface/screen"
)

func TestScreen(t *testing.T) {
	built := fstest.MapFS{"index.html": {Data: []byte("the screen")}, "assets/a-1.js": {Data: []byte("script")}, "secret.txt": {Data: []byte("no page")}}
	for _, c := range []struct {
		files        fstest.MapFS
		method, path string
		status       int
		body         string
	}{
		{built, "GET", "/admin", 308, ""},
		{built, "GET", "/admin/", 200, "the screen"},
		{built, "GET", "/admin/participants/a.example", 200, "the screen"},
		{built, "GET", "/admin/secret.txt", 200, "the screen"},
		{built, "GET", "/admin/assets/a-1.js", 200, "script"},
		{built, "GET", "/admin/assets/none.js", 404, ""},
		{built, "GET", "/admin/assets/", 200, "the screen"},
		{built, "GET", "/admin/api/none", 404, `"not_found"`},
		{built, "POST", "/admin/", 405, ""},
		{fstest.MapFS{}, "GET", "/admin/", 404, "task build"},
	} {
		mux := http.NewServeMux()
		screen.Register(mux, c.files)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
}
