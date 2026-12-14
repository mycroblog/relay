// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mycroblog/relay/internal/adapter/db/postgres/attributegen"
	app "github.com/mycroblog/relay/internal/app/attribute"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// AttributeStore keeps the history of the posts' attributes.
type AttributeStore struct{ db *DB }

var _ app.Store = AttributeStore{}

// Attribute returns the store of the history of the posts' attributes.
func (d *DB) Attribute() AttributeStore { return AttributeStore{d} }

func (s AttributeStore) q() *attributegen.Queries  { return attributegen.New(s.db.Pool) }
func (s AttributeStore) qw() *attributegen.Queries { return s.q() }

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
			if err := s.qw().AddFill(ctx, int32(p)); err != nil { //nolint:gosec // below kernel.Partitions
				return nil, err
			}
		}
	}
	rows, err := s.qw().ClaimFill(ctx, attributegen.ClaimFillParams{Among: partitionsInt32(among), HoldSeconds: hold.Seconds(), Max: int4(limit)})
	out := make([]app.Claim, 0, len(rows))
	for _, r := range rows {
		out = append(out, app.Claim{Partition: int(r.Partition), Position: r.Position, Generation: r.Generation})
	}
	return out, err
}

// Fill implements app.Store.
func (s AttributeStore) Fill(ctx context.Context, c app.Claim, through int64, entries []app.Entry, hold time.Duration) (app.Claim, error) {
	var out app.Claim
	err := pgx.BeginFunc(ctx, s.db.Pool, func(tx pgx.Tx) error {
		q := attributegen.New(tx)
		rows, err := q.RenewFill(ctx, attributegen.RenewFillParams{Position: through, HoldSeconds: hold.Seconds(),
			Partition: int4(c.Partition), Generation: c.Generation})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return app.ErrLost
		}
		for _, e := range entries {
			tags, err := json.Marshal(nonNil(e.Attrs.Tags))
			if err != nil {
				return err
			}
			langs, err := json.Marshal(nonNil(e.Attrs.Langs))
			if err != nil {
				return err
			}
			if err := q.PutEntry(ctx, attributegen.PutEntryParams{Object: e.Object, Record: e.Record, ReceivedAt: e.Received,
				Known: e.Known, Tags: string(tags), Langs: string(langs), ExpiresAt: e.Expires}); err != nil {
				return err
			}
		}
		out = app.Claim{Partition: c.Partition, Position: rows[0].Position, Generation: c.Generation}
		return nil
	})
	if err != nil {
		return c, err
	}
	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Release implements app.Store.
func (s AttributeStore) Release(ctx context.Context, c app.Claim) error {
	return s.qw().ReleaseFill(ctx, attributegen.ReleaseFillParams{Partition: int4(c.Partition), Generation: c.Generation})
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
		e := app.Entry{Object: r.Object, Record: r.Record, Known: r.Known, Received: r.ReceivedAt, Expires: r.ExpiresAt}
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
	n, err := s.qw().TrimEntries(ctx, int4(limit))
	return int(n), err
}

func partitionsInt32(ps []int) []int32 {
	out := make([]int32, len(ps))
	for i, p := range ps {
		out[i] = int4(p)
	}
	return out
}
