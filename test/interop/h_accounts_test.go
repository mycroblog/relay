//go:build interop

package interop

import (
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"github.com/mycroblog/relay/test/interop/probe"
)

// TestLiveAccounts: that an author moved, and that they are gone, with accounts made for it. Only Mastodon tells
// relays of either: Misskey tells them of a move by an Update of the user, which TestLiveKinds covers, and the others
// tell the servers that know the author directly.
func TestLiveAccounts(t *testing.T) {
	needLive(t)
	const from = "open"
	rails := func(format string, args ...any) {
		t.Helper()
		if err := run(t.Context(), from, "bin/rails", "runner", fmt.Sprintf(format, args...)); err != nil {
			t.Fatal(err)
		}
	}
	account := func() string {
		t.Helper()
		n := "tmp" + strings.ToLower(rand.Text()[:8])
		if err := run(t.Context(), from, "bin/tootctl", "accounts", "create", n, "--email", n+"@open.test", "--confirmed", "--approve"); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// known returns the Create of a post of the account that every other server has.
	known := func(name string) *probe.Received {
		t.Helper()
		text := unique("post")
		rails(`PostStatusService.new.call(Account.find_local!(%q), text: %q, visibility: "public")`, name, text)
		r := sent(t, from, arrives, with("Create", text))
		if r == nil {
			t.Fatal("no Create came")
		}
		observe(t, "live.test: post of a new account", from, expect(from, func(to string) bool { return fetches(from, to) }), yes(has, r.Object))
		return r
	}
	t.Run("move", func(t *testing.T) {
		old, next := account(), account()
		r := known(old)
		rails(`AccountAlias.create!(account: Account.find_local!(%q), acct: %q)
			MoveService.new.call(AccountMigration.create!(account: Account.find_local!(%q), acct: %q))`, next, old+"@open.test", old, next+"@open.test")
		move := sent(t, from, arrives, func(m *probe.Received) bool { return m.Type == "Move" && m.Actor == r.Actor })
		if move == nil {
			t.Fatal("no Move came")
		}
		ld := signed(t, move)
		arrive(t, "move of the author", from, expect(from, func(to string) bool { return takesOriginal("Move", from, to, ld) }),
			yes(func(s *server) string { return s.moved }, r.Actor))
	})
	t.Run("deletion", func(t *testing.T) {
		n := account()
		r := known(n)
		if err := run(t.Context(), from, "bin/tootctl", "accounts", "delete", n); err != nil {
			t.Fatal(err)
		}
		gone := sent(t, from, arrives, of("Delete", r.Actor))
		if gone == nil {
			t.Fatal("no Delete came")
		}
		ld := signed(t, gone)
		arrive(t, "deletion of the author", from, expect(from, func(to string) bool { return takesOriginal("Delete", from, to, ld) }), not(yes(has, r.Object)))
	})
}
