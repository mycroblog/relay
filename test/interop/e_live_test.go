//go:build interop

package interop

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const liveHost = "live.test"

// TestLive: every server joins the relay itself (./stack.sh live), and each server's public post, then its edit,
// reaches every other server through it that ADR-0007 §5 says it reaches, and no other. It is skipped when
// live.test does not answer.
func TestLive(t *testing.T) {
	ctx := t.Context()
	if res, err := e.client.Get("https://" + liveHost + "/actor"); err != nil || res.StatusCode != http.StatusOK {
		t.Skipf("live.test is not running (./stack.sh live): %v", err)
	} else {
		_ = res.Body.Close()
	}
	litePub := map[string]bool{"akkoma": true, "gotosocial": true}
	for _, n := range names() {
		s := e.servers[n]
		target := "https://" + liveHost + "/inbox"
		if litePub[n] {
			target = "https://" + liveHost + "/actor"
		}
		if v, _ := s.read(ctx, s.joined, target); v == "1" {
			continue
		}
		if err := s.join(ctx, liveHost); err != nil {
			t.Errorf("%s joining: %v", n, err)
			continue
		}
		wait, cancel := context.WithTimeout(ctx, arrives)
		err := poll(wait, func() (bool, error) { v, err := s.read(wait, s.joined, target); return v == "1", err })
		cancel()
		if err != nil {
			t.Errorf("%s does not hold live.test for accepted: %v", n, err)
		}
	}
	stamp := time.Now().UTC().Format(time.TimeOnly)
	posts := map[string]post{}
	for _, n := range names() {
		p, err := e.servers[n].post(ctx, "live delivery from "+n+" at "+stamp, "public")
		if err != nil {
			t.Errorf("%s posting: %v", n, err)
			continue
		}
		posts[n] = p
	}
	reaches(t, "post", posts, 2*time.Minute, fetches, func(ctx context.Context, s *server, uri string) (bool, error) {
		v, err := s.read(ctx, s.has, uri)
		return v == "1", err
	})
	for n, p := range posts {
		if s := e.servers[n]; s.edit != nil {
			if err := s.edit(ctx, p, "edited live delivery from "+n+" at "+stamp); err != nil {
				t.Errorf("%s editing: %v", n, err)
			}
		} else {
			delete(posts, n)
		}
	}
	// The relay holds an edit back for four minutes (ADR-0004 §7).
	reaches(t, "edit", posts, 8*time.Minute, relayedEdit, func(ctx context.Context, s *server, uri string) (bool, error) {
		v, err := s.read(ctx, s.text, uri)
		return strings.Contains(v, "edited live delivery"), err
	})
}

// reaches waits for each post on every other server, and reports what did not arrive though expected, and what
// arrived though not expected.
func reaches(t *testing.T, what string, posts map[string]post, within time.Duration, expected func(from, to string) bool,
	has func(context.Context, *server, string) (bool, error)) {
	t.Helper()
	var mu sync.Mutex
	var wrong []string
	arrived := 0
	var wg sync.WaitGroup
	for from, p := range posts {
		for _, to := range names() {
			if to == from {
				continue
			}
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(t.Context(), within)
				defer cancel()
				err := poll(ctx, func() (bool, error) { return has(ctx, e.servers[to], p.uri) })
				mu.Lock()
				defer mu.Unlock()
				switch want := expected(from, to); {
				case err == nil && want:
					arrived++
				case err == nil:
					arrived++
					wrong = append(wrong, fmt.Sprintf("the %s arrived though ADR-0007 says it does not: %s → %s", what, from, to))
				case want:
					wrong = append(wrong, fmt.Sprintf("the %s did not arrive: %s → %s", what, from, to))
				}
			})
		}
	}
	wg.Wait()
	slices.Sort(wrong)
	for _, w := range wrong {
		t.Error(w)
	}
	report.notef("live.test: %d of %d %ss arrived, %d unlike ADR-0007", arrived, len(posts)*(len(e.servers)-1), what, len(wrong))
}

// TestLiveCondition: with a condition of the relay itself, only the tagged posts go out, those that come as a URI
// too, which the relay fetches (ADR-0008 §4). It is skipped when live.test does not answer.
func TestLiveCondition(t *testing.T) {
	ctx := t.Context()
	if res, err := e.client.Get("https://" + liveHost + "/actor"); err != nil || res.StatusCode != http.StatusOK {
		t.Skipf("live.test is not running (./stack.sh live): %v", err)
	} else {
		_ = res.Body.Close()
	}
	set := func(condition string) {
		t.Helper()
		if _, err := sql(context.WithoutCancel(ctx), "relay", `UPDATE intake_settings SET condition = '`+condition+`'`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sql(ctx, "relay", `INSERT INTO intake_settings (id, condition, retention_seconds, log_limit) VALUES (1, '{}', 259200, 0)
		ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	set(`{"include_tags":["livefilter"]}`)
	defer set(`{}`)
	stamp := time.Now().UTC().Format(time.TimeOnly)
	tagged, plain := map[string]post{}, map[string]post{}
	for _, n := range names() {
		p, err := e.servers[n].post(ctx, "#livefilter tagged from "+n+" at "+stamp, "public")
		if err != nil {
			t.Errorf("%s posting: %v", n, err)
			continue
		}
		tagged[n] = p
		if p, err = e.servers[n].post(ctx, "untagged from "+n+" at "+stamp, "public"); err != nil {
			t.Errorf("%s posting: %v", n, err)
			continue
		}
		plain[n] = p
	}
	has := func(ctx context.Context, s *server, uri string) (bool, error) {
		v, err := s.read(ctx, s.has, uri)
		return v == "1", err
	}
	reaches(t, "tagged post", tagged, 2*time.Minute, fetches, has)
	reaches(t, "untagged post", plain, 2*time.Minute, func(string, string) bool { return false }, has)
}
