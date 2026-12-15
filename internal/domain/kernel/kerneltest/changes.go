// SPDX-License-Identifier: AGPL-3.0-only

// Package kerneltest checks what every module's store does alike: the record of the changes (ADR-0009 §6).
package kerneltest

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Who is whom the contracts ask in the name of.
var Who = kernel.Who{Kind: kernel.WhoOperator, ID: "op-1", Name: "Alice"}

// Asked is a context in which Who asks for action.
func Asked(ctx context.Context, action string) context.Context {
	return kernel.Doing(kernel.By(ctx, Who), action)
}

// Want is a change that a contract expects, newest first. Before and After are compared as JSON; nil for none.
type Want struct {
	Action, Target string
	Before, After  any
}

// Changes checks that the module recorded exactly want, newest first, and that they page.
func Changes(t *testing.T, module string, list func(ctx context.Context, q kernel.Changes) ([]kernel.Change, error), want ...Want) {
	t.Helper()
	ctx := t.Context()
	got, err := list(ctx, kernel.Changes{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("%d changes, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Module != module || g.Who != Who || g.Action != w.Action || g.Target != w.Target || g.ID == 0 ||
			time.Since(g.At) > time.Hour || time.Since(g.At) < -time.Hour {
			t.Errorf("change %d: %+v, want %+v", i, g, w)
		}
		same(t, i, "before", g.Before, w.Before)
		same(t, i, "after", g.After, w.After)
	}
	// One at a time, and by target.
	var paged []kernel.Change
	until := kernel.Until{}
	for {
		page, err := list(ctx, kernel.Changes{Until: until, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		paged = append(paged, page...)
		until = kernel.Until{At: page[0].At, ID: page[0].ID}
	}
	if len(paged) != len(got) {
		t.Fatalf("paged %d of %d", len(paged), len(got))
	}
	for i := range paged {
		if paged[i].ID != got[i].ID {
			t.Fatalf("paged %d: %d, want %d", i, paged[i].ID, got[i].ID)
		}
	}
	if len(want) > 0 {
		target := want[0].Target
		byTarget, err := list(ctx, kernel.Changes{Target: target, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, w := range want {
			if w.Target == target {
				n++
			}
		}
		if len(byTarget) != n {
			t.Fatalf("%d changes of %s, want %d", len(byTarget), target, n)
		}
	}
}

func same(t *testing.T, i int, what string, got json.RawMessage, want any) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("change %d: %s %s, want none", i, what, got)
		}
		return
	}
	var g, w any
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got, &g); err != nil {
		t.Errorf("change %d: %s %q: %v", i, what, got, err)
		return
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("change %d: %s %s, want %s", i, what, got, b)
	}
}
