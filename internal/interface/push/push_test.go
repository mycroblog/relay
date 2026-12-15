// SPDX-License-Identifier: AGPL-3.0-only

package push_test

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/interface/push"
)

func TestPush(t *testing.T) {
	var done []string
	var fail error
	h := &push.Handler{
		Verify: func(_ context.Context, token string) error {
			if token != "good" {
				return errors.New("another caller")
			}
			return nil
		},
		Record: func(_ context.Context, a recordlog.Arrival) error {
			done = append(done, "record "+string(a.Data))
			return fail
		},
		Work:   func(context.Context) error { done = append(done, "work"); return fail },
		Patrol: func(context.Context) error { done = append(done, "patrol"); return fail },
		Log:    slog.New(slog.DiscardHandler),
	}
	mux := http.NewServeMux()
	h.Register(mux)
	call := func(method, path, auth, body string) int {
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	message := `{"message":{"data":"` + base64.StdEncoding.EncodeToString([]byte("r1")) + `","publishTime":"2026-12-15T01:02:03.4Z"},"subscription":"projects/p/subscriptions/s"}`
	for _, path := range []string{push.RecordsPath, push.WakePath, push.PatrolPath} {
		if s := call("POST", path, "", message); s != http.StatusUnauthorized {
			t.Errorf("%s without a token: %d", path, s)
		}
		if s := call("POST", path, "Bearer bad", message); s != http.StatusForbidden {
			t.Errorf("%s of another: %d", path, s)
		}
		if s := call("GET", path, "Bearer good", ""); s != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d", path, s)
		}
	}
	if len(done) != 0 {
		t.Fatal(done)
	}
	for _, path := range []string{push.RecordsPath, push.WakePath, push.PatrolPath} {
		if s := call("POST", path, "Bearer good", message); s != http.StatusNoContent {
			t.Errorf("%s: %d", path, s)
		}
	}
	if strings.Join(done, ",") != "record r1,work,patrol" {
		t.Fatal(done)
	}
	if s := call("POST", push.RecordsPath, "Bearer good", "{}"); s != http.StatusBadRequest {
		t.Errorf("not a message: %d", s)
	}
	fail = errors.New("down")
	if s := call("POST", push.RecordsPath, "Bearer good", message); s != http.StatusServiceUnavailable {
		t.Errorf("a record that was not taken: %d", s)
	}
}
