// SPDX-License-Identifier: AGPL-3.0-only

package admin

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Source is a module's record of changes (ADR-0009 §6).
type Source struct {
	Module string
	List   func(ctx context.Context, q kernel.Changes) ([]kernel.Change, error)
}

// Cursor is where a page of the merged changes ends: the last change shown.
type Cursor struct {
	At     time.Time `json:"at"`
	Module string    `json:"module"`
	ID     int64     `json:"id"`
}

// Encode is the cursor as it is given to the client.
func (c Cursor) Encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseCursor reads what Encode gave; an empty one is the newest.
func ParseCursor(s string) (*Cursor, error) {
	if s == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, ErrInput
	}
	var c Cursor
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, ErrInput
	}
	return &c, nil
}

// after orders the changes newest first, by time, module and ID: whether a comes after b in a page.
func after(a, b kernel.Change) int {
	return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.Module, a.Module), cmp.Compare(b.ID, a.ID))
}

// Changes merges the modules' records into one page, newest first, of at most limit after the cursor. It
// returns the cursor of the next page, nil at the end. target narrows it to one target.
func Changes(ctx context.Context, p admin.Principal, sources []Source, target string, from *Cursor, limit int) ([]kernel.Change, *Cursor, error) {
	if err := p.Operates(false); err != nil {
		return nil, nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var all []kernel.Change
	for _, s := range sources {
		q := kernel.Changes{Target: target, Limit: limit + 1} // one more tells whether a page follows
		if from != nil {
			switch {
			case s.Module < from.Module: // its changes at the same time come after the cursor's
				q.Until = kernel.Until{At: from.At, ID: math.MaxInt64}
			case s.Module == from.Module:
				q.Until = kernel.Until{At: from.At, ID: from.ID}
			default:
				q.Until = kernel.Until{At: from.At}
			}
		}
		page, err := s.List(ctx, q)
		if err != nil {
			return nil, nil, err
		}
		all = append(all, page...)
	}
	slices.SortFunc(all, after)
	if len(all) <= limit {
		return all, nil, nil
	}
	all = all[:limit]
	last := all[limit-1]
	return all, &Cursor{At: last.At, Module: last.Module, ID: last.ID}, nil
}
