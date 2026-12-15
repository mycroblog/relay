// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/signaturegen"
	app "github.com/mycroblog/relay/internal/app/signature"
)

// RotationStore keeps the change of the relay's key.
type RotationStore struct{ db *DB }

var _ app.RotationStore = RotationStore{}

// Rotation returns the store of the change of the relay's key.
func (d *DB) Rotation() RotationStore { return RotationStore{d} }

func (s RotationStore) q() *signaturegen.Queries  { return signaturegen.New(s.db.Read) }
func (s RotationStore) qw() *signaturegen.Queries { return signaturegen.New(s.db.Write) }

func (s RotationStore) inTx(ctx context.Context, f func(q *signaturegen.Queries) error) error {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(signaturegen.New(tx)); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// KeyState implements app.RotationStore.
func (s RotationStore) KeyState(ctx context.Context) (app.KeyState, error) {
	rows, err := s.q().KeyState(ctx)
	if err != nil || len(rows) == 0 {
		return app.KeyState{}, err
	}
	return app.KeyState{Current: rows[0].CurrentKeyID, Previous: rows[0].PreviousKeyID}, nil
}

// Begin implements app.RotationStore.
func (s RotationStore) Begin(ctx context.Context, current, previous string, hosts map[string]string) error {
	return s.inTx(ctx, func(q *signaturegen.Queries) error {
		if err := q.PutKeyState(ctx, signaturegen.PutKeyStateParams{CurrentKeyID: current, PreviousKeyID: previous}); err != nil {
			return err
		}
		if err := q.ClearSwitches(ctx); err != nil {
			return err
		}
		for _, h := range slices.Sorted(maps.Keys(hosts)) {
			if err := q.AddSwitch(ctx, signaturegen.AddSwitchParams{Host: h, Inbox: hosts[h]}); err != nil {
				return err
			}
		}
		return nil
	})
}

// PutCurrent implements app.RotationStore.
func (s RotationStore) PutCurrent(ctx context.Context, current string) error {
	return s.inTx(ctx, func(q *signaturegen.Queries) error {
		var before app.KeyState
		if rows, err := q.KeyState(ctx); err != nil {
			return err
		} else if len(rows) > 0 {
			before = app.KeyState{Current: rows[0].CurrentKeyID, Previous: rows[0].PreviousKeyID}
		}
		if err := q.PutKeyState(ctx, signaturegen.PutKeyStateParams{CurrentKeyID: current}); err != nil {
			return err
		}
		if err := q.ClearSwitches(ctx); err != nil {
			return err
		}
		a, ok := asked(ctx, "key", before, app.KeyState{Current: current})
		if !ok {
			return nil
		}
		return q.AddChange(ctx, signaturegen.AddChangeParams(a))
	})
}

// Changes implements app.RotationStore.
func (s RotationStore) Changes(ctx context.Context, c kernel.Changes) ([]kernel.Change, error) {
	at, id := untilParams(c.Until)
	rows, err := s.q().Changes(ctx, signaturegen.ChangesParams{Target: c.Target, UntilAt: at, UntilID: id, Lim: limitOf(c.Limit)})
	if err != nil {
		return nil, err
	}
	return changesOf(app.Module, rows, func(r signaturegen.SignatureChange) changeRow { return changeRow(r) })
}

// Pending implements app.RotationStore.
func (s RotationStore) Pending(ctx context.Context) ([]string, error) {
	return s.q().PendingSwitches(ctx)
}

// Due implements app.RotationStore.
func (s RotationStore) Due(ctx context.Context, limit int, hold time.Duration) ([]app.Switch, error) {
	rows, err := s.qw().DueSwitches(ctx, signaturegen.DueSwitchesParams{HoldSeconds: seconds(hold), Max: int64(limit)})
	out := make([]app.Switch, 0, len(rows))
	for _, r := range rows {
		out = append(out, app.Switch{Host: r.Host, Inbox: r.Inbox, Sent: r.Sent == 1, Attempts: int(r.Attempts)})
	}
	return out, err
}

// Sent implements app.RotationStore.
func (s RotationStore) Sent(ctx context.Context, host string, wait time.Duration) error {
	return s.qw().SwitchSent(ctx, signaturegen.SwitchSentParams{WaitSeconds: seconds(wait), Host: host})
}

// Retry implements app.RotationStore.
func (s RotationStore) Retry(ctx context.Context, host string, wait time.Duration, reason string) error {
	return s.qw().SwitchRetry(ctx, signaturegen.SwitchRetryParams{WaitSeconds: seconds(wait), Reason: reason, Host: host})
}

// Switched implements app.RotationStore.
func (s RotationStore) Switched(ctx context.Context, host string) error {
	return s.qw().SwitchDone(ctx, host)
}
