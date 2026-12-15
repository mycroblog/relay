// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/participationgen"
	app "github.com/mycroblog/relay/internal/app/participation"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	"github.com/mycroblog/relay/internal/domain/participation"
)

// ParticipationStore is the store of the participation module.
type ParticipationStore struct{ db *DB }

var _ app.Store = ParticipationStore{}

// Participation returns the store of the participation module.
func (d *DB) Participation() ParticipationStore { return ParticipationStore{d} }

func (s ParticipationStore) q() *participationgen.Queries  { return participationgen.New(s.db.Read) }
func (s ParticipationStore) qw() *participationgen.Queries { return participationgen.New(s.db.Write) }

// inTx runs f in a transaction that holds the write lock from its start, and commits when it returns nil.
func (s ParticipationStore) inTx(ctx context.Context, f func(q *participationgen.Queries) error) error {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(participationgen.New(tx)); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// seconds is a duration as the queries take it: a number of seconds as text.
func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// Settings implements app.Store.
func (s ParticipationStore) Settings(ctx context.Context) (app.Settings, error) {
	r, err := s.q().Settings(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return app.DefaultSettings, nil
	}
	if err != nil {
		return app.Settings{}, err
	}
	return app.Settings{JoinMode: participation.JoinMode(r.JoinMode), DisplayName: r.DisplayName, Summary: r.Summary}, nil
}

// PutSettings implements app.Store.
func (s ParticipationStore) PutSettings(ctx context.Context, v app.Settings) error {
	return s.inTx(ctx, func(q *participationgen.Queries) error {
		before := app.DefaultSettings
		r, err := q.Settings(ctx)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			before = app.Settings{JoinMode: participation.JoinMode(r.JoinMode), DisplayName: r.DisplayName, Summary: r.Summary}
		}
		if err := q.PutSettings(ctx, participationgen.PutSettingsParams{JoinMode: string(v.JoinMode), DisplayName: v.DisplayName, Summary: v.Summary}); err != nil {
			return err
		}
		return note(ctx, q, "settings", before, v)
	})
}

// note records a change asked for under ctx (ADR-0009 §6).
func note(ctx context.Context, q *participationgen.Queries, target string, before, after any) error {
	c, ok := asked(ctx, target, before, after)
	if !ok {
		return nil
	}
	return q.AddChange(ctx, participationgen.AddChangeParams(c))
}

// Changes implements app.Store.
func (s ParticipationStore) Changes(ctx context.Context, c kernel.Changes) ([]kernel.Change, error) {
	at, id := untilParams(c.Until)
	rows, err := s.q().Changes(ctx, participationgen.ChangesParams{Target: c.Target, UntilAt: at, UntilID: id, Lim: limitOf(c.Limit)})
	if err != nil {
		return nil, err
	}
	return changesOf(app.Module, rows, func(r participationgen.ParticipationChange) changeRow { return changeRow(r) })
}

func record(r participationgen.Participant) (app.Record, error) {
	p := participation.Participant{
		Host: r.Host, Actor: r.Actor, Inbox: r.Inbox, Method: participation.Method(r.Method), FollowID: r.FollowID,
		Follow: r.FollowActivity, Approval: participation.Approval(r.Approval), Delivery: participation.Delivery(r.Delivery),
		AcceptDelivered: r.AcceptDelivered == 1, Version: r.Version,
	}
	if r.FollowBackID != "" {
		p.FollowBack = &participation.FollowBack{ID: r.FollowBackID, State: r.FollowBackState}
	}
	created, err := parseTime(r.CreatedAt)
	if err != nil {
		return app.Record{}, err
	}
	var since time.Time
	if r.DeliveringSince.Valid {
		if since, err = parseTime(r.DeliveringSince.String); err != nil {
			return app.Record{}, err
		}
	}
	cond, err := conditionOf(r.Condition)
	if err != nil {
		return app.Record{}, err
	}
	return app.Record{Participant: p, Software: app.Software{Name: r.SoftwareName, Version: r.SoftwareVersion},
		LastResponseError: r.LastResponseError, CreatedAt: created, DeliveringSince: since, Condition: cond}, nil
}

func conditionOf(s string) (filter.Condition, error) {
	var c filter.Condition
	if s == "" {
		return c, nil
	}
	err := json.Unmarshal([]byte(s), &c)
	return c, err
}

func conditionText(c filter.Condition) (string, error) {
	if c.Empty() {
		return "", nil
	}
	b, err := json.Marshal(c)
	return string(b), err
}

// moves returns every participant's moves, oldest first.
func (s ParticipationStore) moves(ctx context.Context) (map[string][]app.Move, error) {
	rows, err := s.q().Moves(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]app.Move{}
	for _, r := range rows {
		at, err := parseTime(r.MovedAt)
		if err != nil {
			return nil, err
		}
		out[r.Host] = append(out[r.Host], app.Move{At: at, Conditioned: r.Conditioned == 1})
	}
	return out, nil
}

// SetCondition implements app.Store.
func (s ParticipationStore) SetCondition(ctx context.Context, host string, c filter.Condition) (bool, error) {
	text, err := conditionText(c)
	if err != nil {
		return false, err
	}
	found := false
	err = s.inTx(ctx, func(q *participationgen.Queries) error {
		r, err := q.Participant(ctx, host)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		was, err := conditionOf(r.Condition)
		if err != nil {
			return err
		}
		if err := q.SetCondition(ctx, participationgen.SetConditionParams{Condition: text, Host: host}); err != nil {
			return err
		}
		if err := note(ctx, q, host, was, c); err != nil {
			return err
		}
		if was.Empty() == c.Empty() || !r.DeliveringSince.Valid {
			return nil
		}
		return q.AddMove(ctx, participationgen.AddMoveParams{Host: host, Conditioned: boolInt(!c.Empty())})
	})
	return found, err
}

// ForgetMoves implements app.Store.
func (s ParticipationStore) ForgetMoves(ctx context.Context, age time.Duration) error {
	_, err := s.qw().ForgetMoves(ctx, seconds(age))
	return err
}

func putParams(p participation.Participant) participationgen.PutParticipantParams {
	v := participationgen.PutParticipantParams{
		Host: p.Host, Actor: p.Actor, Inbox: p.Inbox, Method: string(p.Method), FollowID: p.FollowID, FollowActivity: p.Follow,
		Approval: string(p.Approval), Delivery: string(p.Delivery), AcceptDelivered: boolInt(p.AcceptDelivered), Version: p.Version,
	}
	if p.FollowBack != nil {
		v.FollowBackID, v.FollowBackState = p.FollowBack.ID, p.FollowBack.State
	}
	return v
}

// Participant implements app.Store.
func (s ParticipationStore) Participant(ctx context.Context, host string) (app.Record, bool, error) {
	r, err := s.q().Participant(ctx, host)
	if errors.Is(err, sql.ErrNoRows) {
		return app.Record{}, false, nil
	}
	if err != nil {
		return app.Record{}, false, err
	}
	rec, err := record(r)
	if err != nil {
		return app.Record{}, false, err
	}
	moves, err := s.moves(ctx)
	rec.Moves = moves[host]
	return rec, err == nil, err
}

// Participants implements app.Store.
func (s ParticipationStore) Participants(ctx context.Context, approval participation.Approval) ([]app.Record, error) {
	rows, err := s.q().Participants(ctx, string(approval))
	if err != nil {
		return nil, err
	}
	moves, err := s.moves(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]app.Record, len(rows))
	for i, r := range rows {
		if out[i], err = record(r); err != nil {
			return nil, err
		}
		out[i].Moves = moves[r.Host]
	}
	return out, nil
}

// Update implements app.Store.
func (s ParticipationStore) Update(ctx context.Context, host string, delay time.Duration, change app.Change) (participation.Participant, error) {
	var next participation.Participant
	err := s.inTx(ctx, func(q *participationgen.Queries) error {
		var cur *participation.Participant
		r, err := q.Participant(ctx, host)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			rec, err := record(r)
			if err != nil {
				return err
			}
			cur = &rec.Participant
		}
		var rs []participation.Response
		next, rs, err = change(cur)
		if err != nil {
			return err
		}
		if next.Host != host {
			return fmt.Errorf("postgres: a change of %s returned %s", host, next.Host)
		}
		if err := q.PutParticipant(ctx, putParams(next)); err != nil {
			return err
		}
		if err := note(ctx, q, host, app.StateOf(cur), app.StateOf(&next)); err != nil {
			return err
		}
		for _, resp := range rs {
			if err := q.ReserveResponse(ctx, participationgen.ReserveResponseParams{
				Host: host, Kind: string(resp.Kind), Version: resp.Version, Inbox: resp.Inbox, Body: resp.Body,
				DelaySeconds: seconds(delay),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return next, err
}

// Followers implements app.Store.
func (s ParticipationStore) Followers(ctx context.Context) (int64, error) {
	return s.q().CountFollowers(ctx)
}

// Following implements app.Store.
func (s ParticipationStore) Following(ctx context.Context) (int64, error) {
	return s.q().CountFollowing(ctx)
}

// Claim implements app.Store.
func (s ParticipationStore) Claim(ctx context.Context, lease time.Duration) (app.Reserved, bool, error) {
	token := rand.Text()
	r, err := s.qw().ClaimResponse(ctx, participationgen.ClaimResponseParams{LeaseSeconds: seconds(lease), LeaseToken: token})
	if errors.Is(err, sql.ErrNoRows) {
		return app.Reserved{}, false, nil
	}
	if err != nil {
		return app.Reserved{}, false, err
	}
	created, err := parseTime(r.CreatedAt)
	if err != nil {
		return app.Reserved{}, false, err
	}
	return app.Reserved{ID: r.ID, Host: r.Host, Token: token, Attempts: int(r.Attempts), Created: created,
		Response: participation.Response{Kind: participation.Kind(r.Kind), Version: r.Version, Inbox: r.Inbox, Body: r.Body}}, true, nil
}

// Complete implements app.Store.
func (s ParticipationStore) Complete(ctx context.Context, r app.Reserved, delivered bool, lastError string) error {
	return s.inTx(ctx, func(q *participationgen.Queries) error {
		row, err := q.Participant(ctx, r.Host)
		gone := errors.Is(err, sql.ErrNoRows)
		if err != nil && !gone {
			return err
		}
		n, err := q.DeleteResponse(ctx, participationgen.DeleteResponseParams{ID: r.ID, LeaseToken: r.Token})
		if err != nil {
			return err
		}
		if n == 0 {
			return app.ErrLeaseLost
		}
		if gone {
			return nil
		}
		if delivered {
			rec, err := record(row)
			if err != nil {
				return err
			}
			if err := q.PutParticipant(ctx, putParams(participation.Delivered(rec.Participant, r.Response))); err != nil {
				return err
			}
		}
		return q.SetLastResponseError(ctx, participationgen.SetLastResponseErrorParams{Host: r.Host, LastResponseError: lastError})
	})
}

// Retry implements app.Store.
func (s ParticipationStore) Retry(ctx context.Context, r app.Reserved, delay time.Duration, lastError string) error {
	n, err := s.qw().RetryResponse(ctx, participationgen.RetryResponseParams{ID: r.ID, LeaseToken: r.Token, DelaySeconds: seconds(delay), LastError: lastError})
	if err == nil && n == 0 {
		return app.ErrLeaseLost
	}
	return err
}

// SoftwareDue implements app.Store.
func (s ParticipationStore) SoftwareDue(ctx context.Context, interval time.Duration, limit int) ([]string, error) {
	return s.q().SoftwareDue(ctx, participationgen.SoftwareDueParams{IntervalSeconds: seconds(interval), MaxRows: int64(limit)})
}

// SetSoftware implements app.Store.
func (s ParticipationStore) SetSoftware(ctx context.Context, host string, sw app.Software) error {
	return s.qw().SetSoftware(ctx, participationgen.SetSoftwareParams{Host: host, SoftwareName: sw.Name, SoftwareVersion: sw.Version})
}

// Blocks implements app.Store.
func (s ParticipationStore) Blocks(ctx context.Context) ([]string, error) { return s.q().Blocks(ctx) }

// BlockList implements app.Store.
func (s ParticipationStore) BlockList(ctx context.Context) ([]app.Block, error) {
	rows, err := s.q().BlockList(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]app.Block, 0, len(rows))
	for _, r := range rows {
		created, err := parseTime(r.CreatedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, app.Block{Domain: r.Domain, Reason: r.Reason, Created: created})
	}
	return out, nil
}

// block returns the block of the domain, or nil.
func block(ctx context.Context, q *participationgen.Queries, domain string) (*app.Block, error) {
	r, err := q.Block(ctx, domain)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &app.Block{Domain: r.Domain, Reason: r.Reason}, nil
}

// AddBlock implements app.Store.
func (s ParticipationStore) AddBlock(ctx context.Context, domain, reason string) error {
	return s.inTx(ctx, func(q *participationgen.Queries) error {
		before, err := block(ctx, q, domain)
		if err != nil {
			return err
		}
		if err := q.AddBlock(ctx, participationgen.AddBlockParams{Domain: domain, Reason: reason}); err != nil {
			return err
		}
		return note(ctx, q, domain, before, app.Block{Domain: domain, Reason: reason})
	})
}

// RemoveBlock implements app.Store.
func (s ParticipationStore) RemoveBlock(ctx context.Context, domain string) (bool, error) {
	removed := false
	err := s.inTx(ctx, func(q *participationgen.Queries) error {
		before, err := block(ctx, q, domain)
		if err != nil || before == nil {
			return err
		}
		if _, err := q.RemoveBlock(ctx, domain); err != nil {
			return err
		}
		removed = true
		return note(ctx, q, domain, before, nil)
	})
	return removed, err
}
