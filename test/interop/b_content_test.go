//go:build interop

package interop

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mycroblog/relay/test/interop/probe"
)

// eachSender runs the test with every server as the sender, at once.
func eachSender(t *testing.T, test func(t *testing.T, from string)) {
	for _, from := range names() {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			test(t, from)
		})
	}
}

// TestSend records what each server sends a relay about each kind of action, how it signs the request, and
// whether the author's signature is there and verifies with the embedded contexts.
func TestSend(t *testing.T) {
	eachSender(t, func(t *testing.T, from string) {
		s := e.servers[from]
		record := func(action string, r *probe.Received) {
			if r == nil {
				report.notef("sent: %s: %s: nothing", from, action)
				return
			}
			report.notef("sent: %s: %s: %s by %s, %s, linked data signature: %t", from, action, r.Type,
				strings.TrimPrefix(r.Actor, "https://"), r.Signature.Scheme, signed(t, r))
		}
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Errorf("%s: %v", from, err)
			}
		}
		p, _, r := publish(t, from, "public")
		record("post", r)
		_, _, r = publishMaybe(t, from, "unlisted")
		record("unlisted post", r)

		if s.edit != nil {
			edited := unique("edit")
			check(s.edit(t.Context(), p, edited))
			record("edit", sent(t, from, quiet, with("Update", edited)))
		}
		check(s.boost(t.Context(), p))
		record("boost", sent(t, from, quiet, func(r *probe.Received) bool {
			return r.Type == "Announce" && r.Object == p.uri && !strings.HasSuffix(r.Actor, "/relay")
		}))
		check(s.like(t.Context(), p))
		record("like", sent(t, from, quiet, of("Like", p.uri)))
		check(s.pin(t.Context(), p))
		record("pin", sent(t, from, quiet, with("Add", p.uri)))
		n := unique("name")
		check(s.rename(t.Context(), n))
		record("profile", sent(t, from, quiet, with("Update", n)))
		check(s.remove(t.Context(), p))
		record("delete", sent(t, from, quiet, of("Delete", p.uri)))
	})
}

// TestAnnounce: every server takes a post by the relay's Announce and shows no boost (ADR-0007 §1).
func TestAnnounce(t *testing.T) {
	for _, visibility := range []string{"public", "unlisted"} {
		t.Run(visibility, func(t *testing.T) {
			eachSender(t, func(t *testing.T, from string) {
				p, _, _ := publishMaybe(t, from, visibility)
				deliverAll(t, from, e.relay.Announce(p.uri))
				all := expect(from, func(to string) bool { return takesAnnounce(from, to, visibility) })
				observe(t, "Announce of a post, "+visibility, from, all, yes(has, p.uri))
				// Akkoma keeps the Announce as an activity of the relay.
				none := expect(from, func(to string) bool { return to == "akkoma" && fetches(from, to) })
				observe(t, "The relay's Announce is kept as a boost, "+visibility, from, none, yes(func(s *server) string { return s.boosted }, p.uri))
			})
		})
	}
}

// TestForwardCreate: who takes the author's own Create from the relay.
func TestForwardCreate(t *testing.T) {
	eachSender(t, func(t *testing.T, from string) {
		p, _, r := publish(t, from, "public")
		if r.Type != "Create" {
			t.Skipf("%s sends no Create", from)
		}
		ld := signed(t, r)
		deliverAll(t, from, r.Body)
		observe(t, "Forwarded Create", from, expect(from, func(to string) bool { return takesOriginal("Create", from, to, ld) }), yes(has, p.uri))
	})
}

// TestForwardTampered: a Create whose text was changed on the way keeps its signature, and nobody may take the
// changed text. The Announce still works afterwards.
func TestForwardTampered(t *testing.T) {
	for _, from := range []string{"open", "misskey", "my"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			p, text, r := publish(t, from, "public")
			deliverAll(t, from, bytes.ReplaceAll(r.Body, []byte(text), []byte("forged")))
			observe(t, "Tampered Create", from, expect(from, func(string) bool { return false }), contains(textOf, p.uri, "forged"))
			spread(t, from, p)
		})
	}
}

// TestEdit: an edit by the author's own Update, and by the Announce of the post's Create.
func TestEdit(t *testing.T) {
	eachSender(t, func(t *testing.T, from string) {
		s := e.servers[from]
		if s.edit == nil || from == "akkoma" {
			t.Skipf("%s sends no edits", from)
		}
		for _, by := range []string{"Forwarded Update", "Announce of the Create after an edit"} {
			p, _, create := publish(t, from, "public")
			spread(t, from, p)
			edited := unique("edit")
			// Servers tell edits apart by the second.
			time.Sleep(2 * time.Second)
			if err := s.edit(t.Context(), p, edited); err != nil {
				t.Fatal(err)
			}
			update := sent(t, from, arrives, with("Update", edited))
			if update == nil {
				t.Fatalf("%s sent no Update", from)
			}
			var want expectation
			if by == "Forwarded Update" {
				ld := signed(t, update)
				want = expect(from, func(to string) bool { return takesOriginal("Update", from, to, ld) })
				deliverAll(t, from, update.Body)
			} else {
				want = expect(from, func(to string) bool { return takesCreateAnnounce(from, to) })
				deliverAll(t, from, e.relay.Announce(create.ID))
			}
			observe(t, by, from, want, contains(textOf, p.uri, edited))
		}
	})
}

// TestForwardDelete: who deletes a post by the author's own Delete from the relay.
func TestForwardDelete(t *testing.T) {
	eachSender(t, func(t *testing.T, from string) {
		p, _, _ := publish(t, from, "public")
		spread(t, from, p)
		if err := e.servers[from].remove(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		r := sent(t, from, quiet, of("Delete", p.uri))
		if r == nil {
			t.Skipf("%s sends no Delete", from)
		}
		// Some senders also tell the servers that fetched the post. What is gone before we forward is not ours.
		time.Sleep(5 * time.Second)
		ld := signed(t, r)
		want := expect(from, func(to string) bool { return takesOriginal("Delete", from, to, ld) })
		for to := range want {
			if there, err := yes(has, p.uri)(t.Context(), e.servers[to]); err != nil {
				t.Error(err)
			} else if !there {
				report.notef("delete: %s told %s itself", from, to)
				delete(want, to)
			}
		}
		for to := range want {
			deliver(t, e.relay, to, r.Body)
		}
		observe(t, "Forwarded Delete", from, want, not(yes(has, p.uri)))
	})
}

// TestForwardProfile: who takes a changed profile by the author's own Update from the relay.
func TestForwardProfile(t *testing.T) {
	// Not parallel with itself only: a user has one name.
	eachSender(t, func(t *testing.T, from string) {
		p, _, create := publish(t, from, "public")
		spread(t, from, p)
		n := unique("name")
		if err := e.servers[from].rename(t.Context(), n); err != nil {
			t.Fatal(err)
		}
		r := sent(t, from, quiet, with("Update", n))
		if r == nil {
			t.Skipf("%s sends no Update of its user", from)
		}
		if create.Type == "Create" && r.Actor != create.Actor {
			t.Errorf("the Update is by %s", r.Actor)
		}
		ld := signed(t, r)
		deliverAll(t, from, r.Body)
		observe(t, "Forwarded Update of the author", from, expect(from, func(to string) bool { return takesOriginal("Update of the author", from, to, ld) }),
			contains(name, r.Actor, n))
	})
}

// TestForwardActions: who takes a boost, a like and a pin of the author's own post from the relay.
func TestForwardActions(t *testing.T) {
	// Nobody sends a relay a like: Mastodon sends it to the author alone, and Misskey no reaction to relays.
	for _, a := range []struct {
		kind, typ string
		act       func(*server) func(context.Context, post) error
		query     func(*server) string
		known     bool // whether the receivers have the post already
	}{
		{"boost brings the post", "Announce", func(s *server) func(context.Context, post) error { return s.boost }, has, false},
		{"boost is recorded", "Announce", func(s *server) func(context.Context, post) error { return s.boost }, func(s *server) string { return s.boosted }, true},
		{"pin is recorded", "Add", func(s *server) func(context.Context, post) error { return s.pin }, func(s *server) string { return s.pinned }, true},
	} {
		t.Run(a.kind, func(t *testing.T) {
			eachSender(t, func(t *testing.T, from string) {
				p, _, _ := publish(t, from, "public")
				// Servers pin a few posts at most.
				t.Cleanup(func() { _ = e.servers[from].remove(context.WithoutCancel(t.Context()), p) })
				if a.known {
					spread(t, from, p)
				}
				if err := a.act(e.servers[from])(t.Context(), p); err != nil {
					t.Fatal(err)
				}
				r := sent(t, from, quiet, func(r *probe.Received) bool {
					return r.Type == a.typ && strings.Contains(string(r.Body), p.uri) && !strings.HasSuffix(r.Actor, "/relay")
				})
				if r == nil {
					t.Skipf("%s sends no %s", from, a.typ)
				}
				ld := signed(t, r)
				to := expect(from, func(to string) bool { return takesOriginal(a.kind, from, to, ld) })
				if a.query(e.servers["akkoma"]) == e.servers["akkoma"].boosted {
					delete(to, "akkoma") // it keeps the relay's own Announce there
				}
				for n := range to {
					deliver(t, e.relay, n, r.Body)
				}
				observe(t, "Forwarded "+a.kind, from, to, yes(a.query, p.uri))
			})
		})
	}
}

// TestRFC9421: who takes an Announce signed with RFC 9421, and whether a server signs so after a 401.
func TestRFC9421(t *testing.T) {
	t.Run("send", func(t *testing.T) {
		p, _, _ := publish(t, "open", "public")
		for _, to := range others("open") {
			d, err := e.relay.DeliverSigned(t.Context(), e.relay.Participant(e.servers[to].host).Inbox, e.relay.Announce(p.uri), e.relay.Key(), probe.RFC9421)
			if err != nil {
				t.Errorf("%s: %v", to, err)
				continue
			}
			report.notef("RFC 9421: %s answers %d", to, d.Status)
		}
		observe(t, "Announce signed with RFC 9421", "open", expect("open", takesRFC9421), yes(has, p.uri))
	})
	t.Run("receive", func(t *testing.T) {
		eachSender(t, func(t *testing.T, from string) {
			s := e.servers[from]
			e.relay.RefuseCavage(s.host, true)
			defer e.relay.RefuseCavage(s.host, false)
			p, err := s.post(t.Context(), unique("post"), "public")
			if err != nil {
				t.Fatal(err)
			}
			r := sent(t, from, 20*time.Second, func(r *probe.Received) bool { return r.Object == p.uri })
			report.notef("RFC 9421: %s signs with it after a 401: %t", from, r != nil)
		})
	})
}

// textOf is text, under a name that a local variable does not hide.
func textOf(s *server) string { return text(s) }

// TestEditDelayed: the receivers that fetch an edited post again take Mastodon's edit when the relay forwards it
// once Mastodon's cache of the post has expired (ADR-0007 §3).
func TestEditDelayed(t *testing.T) {
	for _, from := range []string{"mastodon", "open"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			p, _, _ := publish(t, from, "public")
			spread(t, from, p)
			edited := unique("edit")
			time.Sleep(2 * time.Second)
			if err := e.servers[from].edit(t.Context(), p, edited); err != nil {
				t.Fatal(err)
			}
			update := sent(t, from, arrives, with("Update", edited))
			if update == nil {
				t.Fatalf("%s sent no Update", from)
			}
			time.Sleep(mastodonCache + 5*time.Second)
			want := expectation{}
			for _, to := range refetchers {
				want[to] = takesDelayedEdit(to)
				deliver(t, e.relay, to, update.Body)
			}
			observe(t, "Forwarded Update after Mastodon's cache", from, want, contains(textOf, p.uri, edited))
		})
	}
}
