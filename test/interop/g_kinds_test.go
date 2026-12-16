//go:build interop

package interop

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/test/interop/probe"
)

// needLive skips the test when live.test does not answer, and opens it to everyone.
func needLive(t *testing.T) {
	t.Helper()
	res, err := e.client.Get("https://" + liveHost + "/actor")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Skipf("live.test is not running (./stack.sh live): %v", err)
	}
	_ = res.Body.Close()
	liveSettings(t.Context(), t, func(s map[string]any) { s["join_mode"] = "open" })
	for _, n := range names() {
		joinLive(t, n)
	}
}

// liveTarget is what the server knows live.test by.
func liveTarget(n string) string {
	if n == "akkoma" || n == "gotosocial" {
		return "https://" + liveHost + "/actor"
	}
	return "https://" + liveHost + "/inbox"
}

// joinLive has the server join live.test, unless it did.
func joinLive(t *testing.T, n string) {
	t.Helper()
	s := e.servers[n]
	if v, _ := s.read(t.Context(), s.joined, liveTarget(n)); v == "1" {
		return
	}
	if err := s.join(t.Context(), liveHost); err != nil {
		t.Errorf("%s joining: %v", n, err)
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), arrives)
	defer cancel()
	if err := poll(ctx, func() (bool, error) { v, err := s.read(ctx, s.joined, liveTarget(n)); return v == "1", err }); err != nil {
		t.Errorf("%s does not hold live.test for accepted: %v", n, err)
	}
}

// livePost posts, and waits until every other server that can has the post through live.test. It returns what the
// server sent relay.test, which every server takes part in too and which passes nothing on by itself: it tells
// what live.test got.
func livePost(t *testing.T, from string) (post, *probe.Received) {
	t.Helper()
	p, _, r := publish(t, from)
	for _, to := range others(from) {
		if !fetches(from, to) {
			continue
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		err := poll(ctx, func() (bool, error) { return yes(has, p.uri)(ctx, e.servers[to]) })
		cancel()
		if err != nil {
			t.Fatalf("%s did not get %s: %v", to, p.uri, err)
		}
	}
	return p, r
}

// arrive observes only where the kind arrives: where ADR-0007 says that it does not, the sender may have told the
// server by itself, which is none of the relay's business.
func arrive(t *testing.T, scenario, from string, want expectation, check func(context.Context, *server) (bool, error)) {
	t.Helper()
	some := expectation{}
	for to, w := range want {
		if w {
			some[to] = true
		}
	}
	observe(t, "live.test: "+scenario, from, some, check)
}

// TestLiveKinds: every kind that the relay passes on, beside the posts and edits of TestLive, from every server to
// every other (NFR-TEST-1). It arrives where ADR-0007 §2 says that it does.
func TestLiveKinds(t *testing.T) {
	needLive(t)
	t.Run("unlisted post", func(t *testing.T) {
		eachSender(t, func(t *testing.T, from string) {
			p, _, r := publishMaybe(t, from, "unlisted")
			if r == nil {
				report.notef("live.test: %s sends no unlisted post", from)
				t.Skip("sends none")
			}
			observe(t, "live.test: unlisted post", from, expect(from, func(to string) bool { return takesAnnounce(from, to, "unlisted") }), yes(has, p.uri))
		})
	})
	// A boost of a post that the relay has not passed on brings the post, by the original or by the Announce of it.
	t.Run("boost of an unknown post", func(t *testing.T) {
		eachSender(t, func(t *testing.T, from string) {
			p, _, r := publishMaybe(t, from, "unlisted")
			if r != nil {
				t.Skip("the relay has the post already")
			}
			if err := e.servers[from].boost(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			if sent(t, from, quiet, boostOf(p)) == nil {
				report.notef("live.test: %s sends no boost of an unlisted post", from)
				t.Skip("sends none")
			}
			observe(t, "live.test: boost brings the post", from, expect(from, func(to string) bool { return fetches(from, to) && to != "my" }), yes(has, p.uri))
		})
	})
	t.Run("boost and its undoing", func(t *testing.T) {
		eachSender(t, func(t *testing.T, from string) {
			p, _ := livePost(t, from)
			if err := e.servers[from].boost(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			r := sent(t, from, quiet, boostOf(p))
			if r == nil {
				report.notef("live.test: %s sends no boost", from)
				t.Skip("sends none")
			}
			ld := signed(t, r)
			want := expect(from, func(to string) bool { return to != "akkoma" && takesOriginal("boost is recorded", from, to, ld) })
			boosted := func(s *server) string { return s.boosted }
			arrive(t, "boost is recorded", from, want, yes(boosted, p.uri))
			if e.servers[from].unboost == nil {
				return
			}
			if err := e.servers[from].unboost(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			r = sent(t, from, quiet, func(r *probe.Received) bool { return r.Type == "Undo" && strings.Contains(string(r.Body), p.uri) })
			if r == nil {
				report.notef("live.test: %s sends no Undo of a boost", from)
				t.Skip("sends none")
			}
			ld = signed(t, r)
			arrive(t, "boost is undone", from, expect(from, func(to string) bool { return want[to] && takesOriginal("boost is undone", from, to, ld) }),
				not(yes(boosted, p.uri)))
		})
	})
	t.Run("like and pin", func(t *testing.T) {
		eachSender(t, func(t *testing.T, from string) {
			p, _ := livePost(t, from)
			s := e.servers[from]
			t.Cleanup(func() { _ = s.remove(context.WithoutCancel(t.Context()), p) })
			if err := s.like(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			if sent(t, from, quiet, func(r *probe.Received) bool { return strings.Contains(string(r.Body), p.uri) && r.Type == "Like" }) == nil {
				report.notef("live.test: %s sends no like", from)
			} else {
				observe(t, "live.test: like is recorded", from, expect(from, func(string) bool { return false }), yes(func(s *server) string { return s.liked }, p.uri))
			}
			if err := s.pin(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			if sent(t, from, quiet, with("Add", p.uri)) == nil {
				report.notef("live.test: %s sends no pin", from)
				return
			}
			observe(t, "live.test: pin is recorded", from, expect(from, func(to string) bool { return takesOriginal("pin is recorded", from, to, true) }),
				yes(func(s *server) string { return s.pinned }, p.uri))
		})
	})
	t.Run("profile", func(t *testing.T) {
		eachSender(t, func(t *testing.T, from string) {
			_, create := livePost(t, from)
			n := unique("name")
			if err := e.servers[from].rename(t.Context(), n); err != nil {
				t.Fatal(err)
			}
			r := sent(t, from, quiet, with("Update", n))
			if r == nil {
				report.notef("live.test: %s sends no update of its user", from)
				t.Skip("sends none")
			}
			ld := signed(t, r)
			if create.Type == "Create" && r.Actor != create.Actor {
				t.Errorf("the Update is by %s", r.Actor)
			}
			want := expect(from, func(to string) bool { return takesOriginal("Update of the author", from, to, ld) })
			if isMastodon(from) {
				// Mastodon serves the old actor for three minutes, so that the relay sends this one late (ADR-0007 §3.7).
				delete(want, "my")
				ctx, cancel := context.WithTimeout(t.Context(), delivery.EditDelay+arrives)
				defer cancel()
				err := poll(ctx, func() (bool, error) { return contains(name, r.Actor, n)(ctx, e.servers["my"]) })
				report.add("live.test: profile", from, "my", err == nil, true)
				if err != nil {
					t.Errorf("my did not take the change of the author: %v", err)
				}
			}
			arrive(t, "profile", from, want, contains(name, r.Actor, n))
		})
	})
	t.Run("delete", func(t *testing.T) {
		eachSender(t, func(t *testing.T, from string) {
			p, _ := livePost(t, from)
			if err := e.servers[from].remove(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			r := sent(t, from, quiet, of("Delete", p.uri))
			if r == nil {
				report.notef("live.test: %s sends no deletion", from)
				t.Skip("sends none")
			}
			ld := signed(t, r)
			arrive(t, "delete", from, expect(from, func(to string) bool { return takesOriginal("Delete", from, to, ld) }), not(yes(has, p.uri)))
		})
	})
}

// boostOf matches a user's boost of the post: not the relay Announce by which Akkoma sends its posts.
func boostOf(p post) func(*probe.Received) bool {
	return func(r *probe.Received) bool {
		return r.Type == "Announce" && r.Object == p.uri && !strings.HasSuffix(r.Actor, "/relay")
	}
}

// TestLiveLeave: a server that leaves gets nothing and passes nothing on from then on, and all of it again once it
// joins again.
func TestLiveLeave(t *testing.T) {
	needLive(t)
	for _, n := range names() {
		t.Run(n, func(t *testing.T) {
			s := e.servers[n]
			other := "misskey"
			if n == other {
				other = "open"
			}
			if err := s.leave(t.Context(), liveHost); err != nil {
				t.Fatal(err)
			}
			defer joinLive(t, n)
			ctx, cancel := context.WithTimeout(t.Context(), arrives)
			defer cancel()
			if err := poll(ctx, func() (bool, error) {
				v, err := sql(ctx, "relay", "SELECT count(*) FROM participants WHERE host = '"+s.host+"' AND approval = 'accepted'")
				return v == "0", err
			}); err != nil {
				t.Fatalf("it is still a participant: %v", err)
			}
			from, _, _ := publish(t, other)
			own, _, _ := publish(t, n)
			observe(t, "live.test: after leaving, to "+n, other, expectation{n: false}, yes(has, from.uri))
			observe(t, "live.test: after leaving, from it", n, expectation{other: false}, yes(has, own.uri))
			joinLive(t, n)
			if fetches(other, n) {
				from, _, _ = publish(t, other)
				observe(t, "live.test: after joining again, to "+n, other, expectation{n: true}, yes(has, from.uri))
			}
			own, _, _ = publish(t, n)
			observe(t, "live.test: after joining again, from it", n, expectation{other: true}, yes(has, own.uri))
		})
	}
}
