// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"encoding/json"
	"errors"

	"time"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/attributegen"
	app "github.com/mycroblog/relay/internal/app/attribute"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// AttributeStore keeps the history of the posts' attributes.
type AttributeStore struct{ db *DB }

var _ app.Store = AttributeStore{}

// Attribute returns the store of the history of the posts' attributes.
func (d *DB) Attribute() AttributeStore { return AttributeStore{d} }

func (s AttributeStore) q() *attributegen.Queries  { return attributegen.New(s.db.Read) }
func (s AttributeStore) qw() *attributegen.Queries { return attributegen.New(s.db.Write) }

// Claim implements app.Store.
func (s AttributeStore) Claim(ctx context.Context, among []int, limit int, hold time.Duration) ([]app.Claim, error) {
	if len(among) == 0 {
		return nil, nil
	}
	n, err := s.qw().FillRows(ctx)
	if err != nil {
		return nil, err
	}
	if n < kernel.Partitions {
		for p := range kernel.Partitions {
			if err := s.qw().AddFill(ctx, int64(p)); err != nil {
				return nil, err
			}
		}
	}
	ps, err := json.Marshal(among)
	if err != nil {
		return nil, err
	}
	rows, err := s.qw().ClaimFill(ctx, attributegen.ClaimFillParams{Among: string(ps), HoldSeconds: seconds(hold), Max: int64(limit)})
	out := make([]app.Claim, 0, len(rows))
	for _, r := range rows {
		out = append(out, app.Claim{Partition: int(r.Partition), Position: r.Position, Generation: r.Generation})
	}
	return out, err
}

// Fill implements app.Store.
func (s AttributeStore) Fill(ctx context.Context, c app.Claim, through int64, entries []app.Entry, hold time.Duration) (app.Claim, error) {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	q := attributegen.New(tx)
	rows, err := q.RenewFill(ctx, attributegen.RenewFillParams{Position: through, HoldSeconds: seconds(hold),
		Partition: int64(c.Partition), Generation: c.Generation})
	if err == nil && len(rows) == 0 {
		err = app.ErrLost
	}
	for _, e := range entries {
		if err != nil {
			break
		}
		var tags, langs []byte
		if tags, err = json.Marshal(nonNil(e.Attrs.Tags)); err != nil {
			break
		}
		if langs, err = json.Marshal(nonNil(e.Attrs.Langs)); err != nil {
			break
		}
		known := int64(0)
		if e.Known {
			known = 1
		}
		err = q.PutEntry(ctx, attributegen.PutEntryParams{Object: e.Object, Record: e.Record, ReceivedAt: formatTime(e.Received),
			Known: known, Tags: string(tags), Langs: string(langs), ExpiresAt: formatTime(e.Expires)})
	}
	if err != nil {
		return c, errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return c, err
	}
	return app.Claim{Partition: c.Partition, Position: rows[0].Position, Generation: c.Generation}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Release implements app.Store.
func (s AttributeStore) Release(ctx context.Context, c app.Claim) error {
	return s.qw().ReleaseFill(ctx, attributegen.ReleaseFillParams{Partition: int64(c.Partition), Generation: c.Generation})
}

// Filled implements app.Store.
func (s AttributeStore) Filled(ctx context.Context) (map[int]int64, error) {
	rows, err := s.q().FillPositions(ctx)
	out := make(map[int]int64, len(rows))
	for _, r := range rows {
		out[int(r.Partition)] = r.Position
	}
	return out, err
}

// History implements app.Store.
func (s AttributeStore) History(ctx context.Context, objects []string) (map[string][]app.Entry, error) {
	out := map[string][]app.Entry{}
	if len(objects) == 0 {
		return out, nil
	}
	rows, err := s.q().Entries(ctx, objects)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		e := app.Entry{Object: r.Object, Record: r.Record, Known: r.Known == 1}
		if e.Received, err = parseTime(r.ReceivedAt); err != nil {
			return nil, err
		}
		if e.Expires, err = parseTime(r.ExpiresAt); err != nil {
			return nil, err
		}
		if e.Attrs, err = attrsOf(r.Tags, r.Langs); err != nil {
			return nil, err
		}
		out[r.Object] = append(out[r.Object], e)
	}
	return out, nil
}

func attrsOf(tags, langs string) (filter.Attributes, error) {
	var a filter.Attributes
	if err := json.Unmarshal([]byte(tags), &a.Tags); err != nil {
		return a, err
	}
	err := json.Unmarshal([]byte(langs), &a.Langs)
	return a, err
}

// Trim implements app.Store.
func (s AttributeStore) Trim(ctx context.Context, limit int) (int, error) {
	n, err := s.qw().TrimEntries(ctx, int64(limit))
	return int(n), err
}
