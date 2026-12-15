// SPDX-License-Identifier: AGPL-3.0-only

package admin

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// memSource pages its changes as a store does: strictly before (At, ID), newest first.
func memSource(module string, changes []kernel.Change) Source {
	return Source{Module: module, List: func(_ context.Context, q kernel.Changes) ([]kernel.Change, error) {
		var out []kernel.Change
		for _, c := range changes {
			c.Module = module
			if q.Target != "" && c.Target != q.Target {
				continue
			}
			if !q.Until.At.IsZero() && !c.At.Before(q.Until.At) && (!c.At.Equal(q.Until.At) || c.ID >= q.Until.ID) {
				continue
			}
			out = append(out, c)
		}
		slices.SortFunc(out, func(a, b kernel.Change) int {
			if c := b.At.Compare(a.At); c != 0 {
				return c
			}
			return int(b.ID - a.ID)
		})
		if len(out) > q.Limit {
			out = out[:q.Limit]
		}
		return out, nil
	}}
}

func TestChanges(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	sources := []Source{
		memSource("intake", []kernel.Change{{ID: 1, At: at(1)}, {ID: 2, At: at(5)}, {ID: 3, At: at(5)}}),
		memSource("participation", []kernel.Change{{ID: 1, At: at(2)}, {ID: 2, At: at(5)}, {ID: 3, At: at(7)}, {ID: 4, At: at(7), Target: "a"}}),
		memSource("admin", nil),
	}
	op := admin.Principal{Kind: admin.Operator, ID: "o"}
	var got []string
	var from *Cursor
	for range 10 {
		page, next, err := Changes(t.Context(), op, sources, "", from, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page {
			got = append(got, c.Module[:1]+string(rune('0'+c.ID)))
		}
		if next == nil {
			break
		}
		if from, err = ParseCursor(next.Encode()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"p4", "p3", "p2", "i3", "i2", "p1", "i1"}
	if !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if page, _, _ := Changes(t.Context(), op, sources, "a", nil, 10); len(page) != 1 || page[0].ID != 4 {
		t.Fatal(page)
	}
	if _, _, err := Changes(t.Context(), admin.Principal{Kind: admin.Admin, Host: "a"}, sources, "", nil, 10); err == nil {
		t.Fatal("a participant's administrator read the record")
	}
}
