// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/intakegen"
	app "github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// IntakeStore is the store of the intake module.
type IntakeStore struct{ db *DB }

var _ app.Store = IntakeStore{}

// Intake returns the store of the intake module.
func (d *DB) Intake() IntakeStore { return IntakeStore{d} }

func (s IntakeStore) q() *intakegen.Queries  { return intakegen.New(s.db.Read) }
func (s IntakeStore) qw() *intakegen.Queries { return intakegen.New(s.db.Write) }

// key is how the intake's tables name an activity or a URI: its SHA-256, so that a long one costs no more.
func key(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// Settings implements app.Store.
func (s IntakeStore) Settings(ctx context.Context) (app.Settings, error) {
	return settings(ctx, s.q())
}

func settings(ctx context.Context, q *intakegen.Queries) (app.Settings, error) {
	r, err := q.Settings(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return app.DefaultSettings, nil
	}
	if err != nil {
		return app.Settings{}, err
	}
	var c filter.Condition
	if err := json.Unmarshal([]byte(r.Condition), &c); err != nil {
		return app.Settings{}, err
	}
	return app.Settings{Condition: c, Retention: time.Duration(r.RetentionSeconds) * time.Second, LogLimit: r.LogLimit,
		AttributeRetention: time.Duration(r.AttributeRetentionSeconds) * time.Second}, nil
}

// inTx runs f in a transaction, and commits when it returns nil.
func (s IntakeStore) inTx(ctx context.Context, f func(q *intakegen.Queries) error) error {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	q := intakegen.New(tx)
	if err := f(q); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// PutSettings implements app.Store.
func (s IntakeStore) PutSettings(ctx context.Context, v app.Settings) error {
	c, err := json.Marshal(v.Condition)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(q *intakegen.Queries) error {
		before, err := settings(ctx, q)
		if err != nil {
			return err
		}
		if err := q.PutSettings(ctx, intakegen.PutSettingsParams{Condition: string(c), RetentionSeconds: int64(v.Retention / time.Second),
			LogLimit: v.LogLimit, AttributeRetentionSeconds: int64(v.AttributeRetention / time.Second)}); err != nil {
			return err
		}
		a, ok := asked(ctx, "settings", app.StateOf(before), app.StateOf(v))
		if !ok {
			return nil
		}
		return q.AddChange(ctx, intakegen.AddChangeParams(a))
	})
}

// Changes implements app.Store.
func (s IntakeStore) Changes(ctx context.Context, c kernel.Changes) ([]kernel.Change, error) {
	at, id := untilParams(c.Until)
	rows, err := s.q().Changes(ctx, intakegen.ChangesParams{Target: c.Target, UntilAt: at, UntilID: id, Lim: limitOf(c.Limit)})
	if err != nil {
		return nil, err
	}
	return changesOf(app.Module, rows, func(r intakegen.IntakeChange) changeRow { return changeRow(r) })
}

// Claim implements app.Store. The write connection makes the hold and the look at the state one step.
func (s IntakeStore) Claim(ctx context.Context, activity, token string, hold time.Duration) (app.Claimed, error) {
	k := key(activity)
	held, err := s.qw().HoldActivity(ctx, intakegen.HoldActivityParams{Key: k, Token: token, HoldSeconds: seconds(hold)})
	if err != nil {
		return 0, err
	}
	if len(held) > 0 {
		return app.Mine, nil
	}
	state, err := s.qw().ActivityState(ctx, k)
	if err != nil {
		return 0, err
	}
	if len(state) > 0 && state[0] == "taken" {
		return app.Taken, nil
	}
	return app.Busy, nil
}

// Release implements app.Store.
func (s IntakeStore) Release(ctx context.Context, activity, token string) error {
	return s.qw().ReleaseActivity(ctx, intakegen.ReleaseActivityParams{Key: key(activity), Token: token})
}

// Settle implements app.Store.
func (s IntakeStore) Settle(ctx context.Context, activity string, keep time.Duration, marks []intake.Mark) error {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	q := intakegen.New(tx)
	err = q.TakeActivity(ctx, intakegen.TakeActivityParams{Key: key(activity), KeepSeconds: seconds(keep)})
	for _, m := range marks {
		if err != nil {
			break
		}
		err = q.Mark(ctx, intakegen.MarkParams{Kind: string(m.Kind), Key: key(m.URI), Value: m.Value, KeepSeconds: seconds(keep)})
	}
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// Known implements app.Store.
func (s IntakeStore) Known(ctx context.Context, post, author string) (intake.Known, error) {
	var p []byte
	if post != "" {
		p = key(post)
	}
	rows, err := s.q().Marks(ctx, intakegen.MarksParams{Post: p, Author: key(author)})
	var k intake.Known
	for _, r := range rows {
		switch intake.MarkKind(r.Kind) {
		case intake.DeletedPost:
			k.PostDeleted = true
		case intake.DeletedAuthor:
			k.AuthorDeleted = true
		case intake.RelayedPost:
			k.Relayed, k.Create = true, r.Value
		}
	}
	return k, err
}

// Sweep implements app.Store.
func (s IntakeStore) Sweep(ctx context.Context, limit int) (int, error) {
	n, err := s.qw().SweepActivities(ctx, int64(limit))
	if err != nil || int(n) >= limit {
		return int(n), err
	}
	m, err := s.qw().SweepMarks(ctx, int64(limit)-n)
	return int(n + m), err
}
