// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"math"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// changeRow is a row of a module's table of changes: every module's generated row converts to it.
type changeRow struct {
	ID        int64
	ChangedAt string
	WhoKind   string
	WhoID     string
	WhoName   string
	Action    string
	Target    string
	OldValue  string
	NewValue  string
}

// addChange are the parameters of a module's AddChange: every module's converts from it.
type addChange struct {
	WhoKind  string
	WhoID    string
	WhoName  string
	Action   string
	Target   string
	OldValue string
	NewValue string
}

// asked returns the change to record of the target when someone asked for it under ctx (ADR-0009 §6).
func asked(ctx context.Context, target string, before, after any) (addChange, bool) {
	a, ok := kernel.AskedOf(ctx)
	if !ok {
		return addChange{}, false
	}
	return addChange{WhoKind: a.Who.Kind, WhoID: a.Who.ID, WhoName: a.Who.Name, Action: a.Action, Target: target,
		OldValue: string(kernel.Marshal(before)), NewValue: string(kernel.Marshal(after))}, true
}

// untilParams are a page's bound as the queries take it.
func untilParams(u kernel.Until) (string, int64) {
	if u.At.IsZero() {
		return "9999-12-31T23:59:59.999Z", math.MaxInt64
	}
	return formatTime(u.At), u.ID
}

func limitOf(n int) int64 {
	if n <= 0 || n > 1000 {
		return 1000
	}
	return int64(n)
}

func changeOf(module string, r changeRow) (kernel.Change, error) {
	at, err := parseTime(r.ChangedAt)
	if err != nil {
		return kernel.Change{}, err
	}
	c := kernel.Change{ID: r.ID, At: at, Module: module, Who: kernel.Who{Kind: r.WhoKind, ID: r.WhoID, Name: r.WhoName},
		Action: r.Action, Target: r.Target}
	if r.OldValue != "" {
		c.Before = []byte(r.OldValue)
	}
	if r.NewValue != "" {
		c.After = []byte(r.NewValue)
	}
	return c, nil
}

func changesOf[T any](module string, rows []T, conv func(T) changeRow) ([]kernel.Change, error) {
	out := make([]kernel.Change, 0, len(rows))
	for _, r := range rows {
		c, err := changeOf(module, conv(r))
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}
