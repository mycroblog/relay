// SPDX-License-Identifier: AGPL-3.0-only

// Package intaketest holds the contract that every store of the intake keeps.
package intaketest

import (
	"strings"
	"testing"
	"time"

	app "github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
)

// Store checks a store of an empty database.
func Store(t *testing.T, s app.Store) {
	t.Run("settings", func(t *testing.T) { settings(t, s) })
	t.Run("claims", func(t *testing.T) { claims(t, s) })
	t.Run("marks", func(t *testing.T) { marks(t, s) })
	t.Run("sweep", func(t *testing.T) { sweep(t, s) })
	t.Run("changes", func(t *testing.T) { changes(t, s) })
}

func changes(t *testing.T, s app.Store) {
	ctx := t.Context()
	want := app.Settings{Condition: filter.Condition{IncludeTags: []string{"go"}}, Retention: time.Hour, LogLimit: 5, AttributeRetention: 2 * time.Hour}
	if err := s.PutSettings(kerneltest.Asked(ctx, "settings.put"), want); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSettings(ctx, app.DefaultSettings); err != nil { // not asked: not recorded
		t.Fatal(err)
	}
	kerneltest.Changes(t, app.Module, s.Changes,
		kerneltest.Want{Action: "settings.put", Target: "settings", Before: app.StateOf(app.DefaultSettings), After: app.StateOf(want)})
}

func settings(t *testing.T, s app.Store) {
	ctx := t.Context()
	got, err := s.Settings(ctx)
	if err != nil || got.Retention != app.DefaultSettings.Retention || !got.Condition.Empty() || got.LogLimit != 0 ||
		got.AttributeRetention != app.DefaultSettings.AttributeRetention {
		t.Fatalf("default: %+v %v", got, err)
	}
	want := app.Settings{
		Condition: filter.Condition{IncludeTags: []string{"go", "リレー"}, ExcludeTags: []string{"spam"}, IncludeLangs: []string{"en"},
			ExcludeLangs: []string{"ja"}, RejectUnlabeled: true},
		Retention: 36 * time.Hour, LogLimit: 1 << 30, AttributeRetention: 90 * 24 * time.Hour,
	}
	if err := s.PutSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err = s.Settings(ctx)
	if err != nil || got.Retention != want.Retention || got.LogLimit != want.LogLimit || got.AttributeRetention != want.AttributeRetention ||
		strings.Join(got.Condition.IncludeTags, ",") != "go,リレー" || strings.Join(got.Condition.ExcludeTags, ",") != "spam" ||
		strings.Join(got.Condition.IncludeLangs, ",") != "en" || strings.Join(got.Condition.ExcludeLangs, ",") != "ja" ||
		!got.Condition.RejectUnlabeled {
		t.Fatalf("%+v %v", got, err)
	}
	if err := s.PutSettings(ctx, app.DefaultSettings); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Settings(ctx); !got.Condition.Empty() {
		t.Fatalf("put back: %+v", got)
	}
}

func claim(t *testing.T, s app.Store, activity, token string, hold time.Duration, want app.Claimed) {
	t.Helper()
	got, err := s.Claim(t.Context(), activity, token, hold)
	if err != nil || got != want {
		t.Fatalf("claim of %.40s by %s: %d %v, want %d", activity, token, got, err, want)
	}
}

func claims(t *testing.T, s app.Store) {
	ctx := t.Context()
	a := "https://a.example/activities/1"
	claim(t, s, a, "one", time.Minute, app.Mine)
	claim(t, s, a, "two", time.Minute, app.Busy)
	if err := s.Release(ctx, a, "two"); err != nil {
		t.Fatal(err)
	}
	claim(t, s, a, "two", time.Minute, app.Busy) // another's release leaves the hold
	if err := s.Release(ctx, a, "one"); err != nil {
		t.Fatal(err)
	}
	claim(t, s, a, "two", time.Minute, app.Mine)
	if err := s.Settle(ctx, a, time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	claim(t, s, a, "three", time.Minute, app.Taken)
	if err := s.Release(ctx, a, "two"); err != nil {
		t.Fatal(err)
	}
	claim(t, s, a, "three", time.Minute, app.Taken) // a release does not undo the taking

	// An expired hold is free.
	b := "https://a.example/activities/2"
	claim(t, s, b, "one", -time.Second, app.Mine)
	claim(t, s, b, "two", time.Minute, app.Mine)
	claim(t, s, b, "one", time.Minute, app.Busy)

	// So is an activity whose record expired.
	c := "https://a.example/activities/3"
	claim(t, s, c, "one", time.Minute, app.Mine)
	if err := s.Settle(ctx, c, -time.Second, nil); err != nil {
		t.Fatal(err)
	}
	claim(t, s, c, "two", time.Minute, app.Mine)

	// Settling without a hold records it all the same; long ids are taken whole.
	long := "https://a.example/" + strings.Repeat("x", 8000)
	if err := s.Settle(ctx, long, time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	claim(t, s, long, "one", time.Minute, app.Taken)
	claim(t, s, long+"y", "one", time.Minute, app.Mine)
}

func known(t *testing.T, s app.Store, post, author string, want intake.Known) {
	t.Helper()
	got, err := s.Known(t.Context(), post, author)
	if err != nil || got != want {
		t.Fatalf("known %s %s: %+v %v, want %+v", post, author, got, err, want)
	}
}

func marks(t *testing.T, s app.Store) {
	ctx := t.Context()
	post, author := "https://a.example/notes/1", "https://a.example/users/alice"
	known(t, s, post, author, intake.Known{})
	if err := s.Settle(ctx, "https://a.example/c/1", time.Hour, []intake.Mark{{Kind: intake.RelayedPost, URI: post, Value: "https://a.example/c/1"}}); err != nil {
		t.Fatal(err)
	}
	known(t, s, post, author, intake.Known{Relayed: true, Create: "https://a.example/c/1"})
	// A boost of the post keeps the Create's id.
	if err := s.Settle(ctx, "https://a.example/b/1", time.Hour, []intake.Mark{{Kind: intake.RelayedPost, URI: post}}); err != nil {
		t.Fatal(err)
	}
	known(t, s, post, author, intake.Known{Relayed: true, Create: "https://a.example/c/1"})
	known(t, s, "", author, intake.Known{})
	if err := s.Settle(ctx, "https://a.example/d/1", time.Hour, []intake.Mark{{Kind: intake.DeletedPost, URI: post}}); err != nil {
		t.Fatal(err)
	}
	known(t, s, post, author, intake.Known{Relayed: true, Create: "https://a.example/c/1", PostDeleted: true})
	if err := s.Settle(ctx, "https://a.example/d/2", time.Hour, []intake.Mark{{Kind: intake.DeletedAuthor, URI: author}}); err != nil {
		t.Fatal(err)
	}
	known(t, s, "", author, intake.Known{AuthorDeleted: true})
	// A post's marks are not an author's, and a mark again keeps one.
	known(t, s, author, post, intake.Known{})
	if err := s.Settle(ctx, "https://a.example/d/3", time.Hour, []intake.Mark{{Kind: intake.DeletedPost, URI: post}, {Kind: intake.DeletedPost, URI: post}}); err != nil {
		t.Fatal(err)
	}
	// An expired mark is not known.
	other := "https://a.example/notes/2"
	if err := s.Settle(ctx, "https://a.example/d/4", -time.Second, []intake.Mark{{Kind: intake.DeletedPost, URI: other}}); err != nil {
		t.Fatal(err)
	}
	known(t, s, other, author, intake.Known{AuthorDeleted: true})
	// A mark is kept for the longest of the times it was given.
	if err := s.Settle(ctx, "https://a.example/d/5", time.Hour, []intake.Mark{{Kind: intake.DeletedPost, URI: other}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Settle(ctx, "https://a.example/d/6", -time.Second, []intake.Mark{{Kind: intake.DeletedPost, URI: other}}); err != nil {
		t.Fatal(err)
	}
	known(t, s, other, author, intake.Known{PostDeleted: true, AuthorDeleted: true})
}

func sweep(t *testing.T, s app.Store) {
	ctx := t.Context()
	for {
		n, err := s.Sweep(ctx, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	gone := "https://a.example/notes/swept"
	for i := range 5 {
		a := "https://a.example/swept/" + string(rune('a'+i))
		claim(t, s, a+"/hold", "one", -time.Second, app.Mine)
		if err := s.Settle(ctx, a, -time.Second, []intake.Mark{{Kind: intake.DeletedPost, URI: gone + string(rune('a'+i))}}); err != nil {
			t.Fatal(err)
		}
	}
	kept := "https://a.example/kept"
	if err := s.Settle(ctx, kept, time.Hour, []intake.Mark{{Kind: intake.DeletedPost, URI: kept}}); err != nil {
		t.Fatal(err)
	}
	total := 0
	for {
		n, err := s.Sweep(ctx, 4)
		if err != nil {
			t.Fatal(err)
		}
		if n > 4 {
			t.Fatalf("swept %d with a limit of 4", n)
		}
		total += n
		if n == 0 {
			break
		}
	}
	if total != 15 {
		t.Fatalf("swept %d, want 15", total)
	}
	claim(t, s, kept, "one", time.Minute, app.Taken)
	known(t, s, kept, "", intake.Known{PostDeleted: true})
}
