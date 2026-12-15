// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"errors"
	"time"

	"database/sql"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/admingen"
	app "github.com/mycroblog/relay/internal/app/admin"
	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// AdminStore is the store of the administration module.
type AdminStore struct{ db *DB }

var _ app.Store = AdminStore{}

// Admin returns the store of the administration module.
func (d *DB) Admin() AdminStore { return AdminStore{d} }

func (s AdminStore) q() *admingen.Queries  { return admingen.New(s.db.Read) }
func (s AdminStore) qw() *admingen.Queries { return admingen.New(s.db.Write) }

// inTx runs f in a transaction that holds the write lock from its start, and commits when it returns nil.
func (s AdminStore) inTx(ctx context.Context, f func(q *admingen.Queries) error) error {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(admingen.New(tx)); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// noteAdmin records a change asked for under ctx (ADR-0009 §6).
func noteAdmin(ctx context.Context, q *admingen.Queries, target string, before, after any) error {
	c, ok := asked(ctx, target, before, after)
	if !ok {
		return nil
	}
	return q.AddChange(ctx, admingen.AddChangeParams(c))
}

func operatorOf(r admingen.Operator) (app.Operator, error) {
	created, err := parseTime(r.CreatedAt)
	return app.Operator{ID: r.ID, Name: r.Name, Handle: r.Handle, Created: created}, err
}

func oneOperator(r admingen.Operator, err error) (app.Operator, bool, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return app.Operator{}, false, nil
	}
	if err != nil {
		return app.Operator{}, false, err
	}
	o, err := operatorOf(r)
	return o, err == nil, err
}

// Operators implements app.Store.
func (s AdminStore) Operators(ctx context.Context) ([]app.Operator, error) {
	rows, err := s.q().Operators(ctx)
	out := make([]app.Operator, 0, len(rows))
	for _, r := range rows {
		o, err := operatorOf(r)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, err
}

// Operator implements app.Store.
func (s AdminStore) Operator(ctx context.Context, id string) (app.Operator, bool, error) {
	return oneOperator(s.q().Operator(ctx, id))
}

// OperatorByHandle implements app.Store.
func (s AdminStore) OperatorByHandle(ctx context.Context, handle []byte) (app.Operator, bool, error) {
	return oneOperator(s.q().OperatorByHandle(ctx, handle))
}

// OperatorByIdentity implements app.Store.
func (s AdminStore) OperatorByIdentity(ctx context.Context, issuer, subject string) (app.Operator, bool, error) {
	return oneOperator(s.q().OperatorByIdentity(ctx, admingen.OperatorByIdentityParams{Issuer: issuer, Subject: subject}))
}

// AddOperator implements app.Store.
func (s AdminStore) AddOperator(ctx context.Context, invitation []byte, o app.Operator, p *app.Passkey, i *app.Identity) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		used, err := q.UseInvitation(ctx, invitation)
		if err != nil {
			return err
		}
		if len(used) == 0 {
			return app.ErrInvitation
		}
		if err := q.AddOperator(ctx, admingen.AddOperatorParams{ID: o.ID, Name: o.Name, Handle: o.Handle}); err != nil {
			return err
		}
		if p != nil {
			if err := q.AddPasskey(ctx, admingen.AddPasskeyParams{ID: p.ID, Operator: o.ID, Name: p.Name, Data: p.Data}); err != nil {
				return err
			}
		}
		if i != nil {
			if err := q.AddIdentity(ctx, admingen.AddIdentityParams{Issuer: i.Issuer, Subject: i.Subject, Operator: o.ID}); err != nil {
				return err
			}
		}
		return noteAdmin(ctx, q, "operator:"+o.ID, nil, app.OperatorState{Name: o.Name, Invitation: used[0].Kind, InvitedBy: used[0].InvitedBy})
	})
}

// RemoveOperator implements app.Store.
func (s AdminStore) RemoveOperator(ctx context.Context, id string) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		all, err := q.LockOperators(ctx)
		if err != nil {
			return err
		}
		o, found, err := oneOperator(q.Operator(ctx, id))
		if err != nil {
			return err
		}
		if !found {
			return app.ErrNotFound
		}
		if len(all) <= 1 {
			return app.ErrLastOperator
		}
		if _, err := q.RemoveOperator(ctx, id); err != nil {
			return err
		}
		return noteAdmin(ctx, q, "operator:"+id, app.OperatorState{Name: o.Name}, nil)
	})
}

func passkeyOf(r admingen.OperatorPasskey) (app.Passkey, error) {
	created, err := parseTime(r.CreatedAt)
	if err != nil {
		return app.Passkey{}, err
	}
	used, err := nullTime(r.UsedAt)
	return app.Passkey{ID: r.ID, Operator: r.Operator, Name: r.Name, Data: r.Data, Created: created, Used: used}, err
}

func nullTime(t sql.NullString) (time.Time, error) {
	if !t.Valid {
		return time.Time{}, nil
	}
	return parseTime(t.String)
}

// Passkeys implements app.Store.
func (s AdminStore) Passkeys(ctx context.Context, operator string) ([]app.Passkey, error) {
	rows, err := s.q().Passkeys(ctx, operator)
	out := make([]app.Passkey, 0, len(rows))
	for _, r := range rows {
		p, err := passkeyOf(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, err
}

// Passkey implements app.Store.
func (s AdminStore) Passkey(ctx context.Context, id []byte) (app.Passkey, bool, error) {
	rows, err := s.q().Passkey(ctx, id)
	if err != nil || len(rows) == 0 {
		return app.Passkey{}, false, err
	}
	p, err := passkeyOf(rows[0])
	return p, err == nil, err
}

// AddPasskey implements app.Store.
func (s AdminStore) AddPasskey(ctx context.Context, p app.Passkey) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		if err := q.AddPasskey(ctx, admingen.AddPasskeyParams{ID: p.ID, Operator: p.Operator, Name: p.Name, Data: p.Data}); err != nil {
			return err
		}
		return noteAdmin(ctx, q, "operator:"+p.Operator, nil, app.LoginState{Passkey: p.Name})
	})
}

// UsePasskey implements app.Store.
func (s AdminStore) UsePasskey(ctx context.Context, id, data []byte) error {
	return s.qw().UsePasskey(ctx, admingen.UsePasskeyParams{ID: id, Data: data})
}

// keepsALogin fails when the operator has no way left to log in.
func keepsALogin(ctx context.Context, q *admingen.Queries, operator string) error {
	n, err := q.CountLogins(ctx, operator)
	if err != nil {
		return err
	}
	if n == 0 {
		return app.ErrLastLogin
	}
	return nil
}

// RemovePasskey implements app.Store.
func (s AdminStore) RemovePasskey(ctx context.Context, operator string, id []byte) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		if _, err := q.LockOperator(ctx, operator); err != nil {
			return err
		}
		rows, err := q.Passkey(ctx, id)
		if err != nil {
			return err
		}
		if len(rows) == 0 || rows[0].Operator != operator {
			return app.ErrNotFound
		}
		if _, err := q.RemovePasskey(ctx, admingen.RemovePasskeyParams{Operator: operator, ID: id}); err != nil {
			return err
		}
		if err := keepsALogin(ctx, q, operator); err != nil {
			return err
		}
		return noteAdmin(ctx, q, "operator:"+operator, app.LoginState{Passkey: rows[0].Name}, nil)
	})
}

// Identities implements app.Store.
func (s AdminStore) Identities(ctx context.Context, operator string) ([]app.Identity, error) {
	rows, err := s.q().Identities(ctx, operator)
	out := make([]app.Identity, 0, len(rows))
	for _, r := range rows {
		created, err := parseTime(r.CreatedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, app.Identity{Operator: r.Operator, Issuer: r.Issuer, Subject: r.Subject, Created: created})
	}
	return out, err
}

// AddIdentity implements app.Store.
func (s AdminStore) AddIdentity(ctx context.Context, i app.Identity) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		if err := q.AddIdentity(ctx, admingen.AddIdentityParams{Issuer: i.Issuer, Subject: i.Subject, Operator: i.Operator}); err != nil {
			return err
		}
		return noteAdmin(ctx, q, "operator:"+i.Operator, nil, app.LoginState{Issuer: i.Issuer, Subject: i.Subject})
	})
}

// RemoveIdentity implements app.Store.
func (s AdminStore) RemoveIdentity(ctx context.Context, operator, issuer, subject string) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		if _, err := q.LockOperator(ctx, operator); err != nil {
			return err
		}
		n, err := q.RemoveIdentity(ctx, admingen.RemoveIdentityParams{Operator: operator, Issuer: issuer, Subject: subject})
		if err != nil {
			return err
		}
		if n == 0 {
			return app.ErrNotFound
		}
		if err := keepsALogin(ctx, q, operator); err != nil {
			return err
		}
		return noteAdmin(ctx, q, "operator:"+operator, app.LoginState{Issuer: issuer, Subject: subject}, nil)
	})
}

// AddInvitation implements app.Store.
func (s AdminStore) AddInvitation(ctx context.Context, i app.Invitation, ttl time.Duration) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		if err := q.AddInvitation(ctx, admingen.AddInvitationParams{Hash: i.Hash, Kind: i.Kind, Name: i.Name, InvitedBy: i.By,
			TtlSeconds: seconds(ttl)}); err != nil {
			return err
		}
		return noteAdmin(ctx, q, "invitation", nil, i)
	})
}

// Invitation implements app.Store.
func (s AdminStore) Invitation(ctx context.Context, hash []byte) (app.Invitation, bool, error) {
	rows, err := s.q().Invitation(ctx, hash)
	if err != nil || len(rows) == 0 {
		return app.Invitation{}, false, err
	}
	r := rows[0]
	expires, err := parseTime(r.ExpiresAt)
	return app.Invitation{Hash: hash, Kind: r.Kind, Name: r.Name, By: r.InvitedBy, Expires: expires}, err == nil, err
}

// AddSession implements app.Store.
func (s AdminStore) AddSession(ctx context.Context, v app.Session, life, idle time.Duration) error {
	return s.qw().AddSession(ctx, admingen.AddSessionParams{Hash: v.Hash, Kind: string(v.Kind), Operator: sql.NullString{String: v.Operator, Valid: v.Operator != ""},
		Host: v.Host, Name: v.Name, LifeSeconds: seconds(life), FirstIdleSeconds: seconds(min(life, idle))})
}

// Session implements app.Store.
func (s AdminStore) Session(ctx context.Context, hash []byte, idle time.Duration) (app.Session, bool, error) {
	rows, err := s.qw().TouchSession(ctx, admingen.TouchSessionParams{Hash: hash, IdleSeconds: seconds(idle)})
	if err != nil || len(rows) == 0 {
		return app.Session{}, false, err
	}
	r := rows[0]
	expires, err := parseTime(r.ExpiresAt)
	return app.Session{Hash: hash, Kind: admin.Kind(r.Kind), Operator: r.Operator.String, Host: r.Host, Name: r.Name, Expires: expires}, err == nil, err
}

// RemoveSession implements app.Store.
func (s AdminStore) RemoveSession(ctx context.Context, hash []byte) error {
	return s.qw().RemoveSession(ctx, hash)
}

// AddToken implements app.Store.
func (s AdminStore) AddToken(ctx context.Context, t app.Token) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		if err := q.AddToken(ctx, admingen.AddTokenParams{ID: t.ID, Hash: t.Hash, Name: t.Name, Write: boolInt(t.Write), Operator: t.Operator,
			ExpiresAt: formatTime(t.Expires)}); err != nil {
			return err
		}
		return noteAdmin(ctx, q, "token:"+t.ID, nil, app.TokenStateOf(t))
	})
}

// Tokens implements app.Store.
func (s AdminStore) Tokens(ctx context.Context) ([]app.Token, error) {
	rows, err := s.q().Tokens(ctx)
	out := make([]app.Token, 0, len(rows))
	for _, r := range rows {
		expires, err1 := parseTime(r.ExpiresAt)
		created, err2 := parseTime(r.CreatedAt)
		used, err3 := nullTime(r.UsedAt)
		if err := errors.Join(err1, err2, err3); err != nil {
			return nil, err
		}
		out = append(out, app.Token{ID: r.ID, Name: r.Name, Write: r.Write == 1, Operator: r.Operator, Expires: expires, Created: created, Used: used})
	}
	return out, err
}

// TokenByHash implements app.Store.
func (s AdminStore) TokenByHash(ctx context.Context, hash []byte) (app.Token, bool, error) {
	rows, err := s.qw().UseToken(ctx, hash)
	if err != nil || len(rows) == 0 {
		return app.Token{}, false, err
	}
	r := rows[0]
	expires, err1 := parseTime(r.ExpiresAt)
	created, err2 := parseTime(r.CreatedAt)
	if err := errors.Join(err1, err2); err != nil {
		return app.Token{}, false, err
	}
	return app.Token{ID: r.ID, Hash: hash, Name: r.Name, Write: r.Write == 1, Operator: r.Operator, Expires: expires, Created: created}, true, nil
}

// RemoveToken implements app.Store.
func (s AdminStore) RemoveToken(ctx context.Context, id string) error {
	return s.inTx(ctx, func(q *admingen.Queries) error {
		rows, err := q.Token(ctx, id)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return app.ErrNotFound
		}
		if _, err := q.RemoveToken(ctx, id); err != nil {
			return err
		}
		r := rows[0]
		expires, err := parseTime(r.ExpiresAt)
		if err != nil {
			return err
		}
		return noteAdmin(ctx, q, "token:"+id, app.TokenStateOf(app.Token{ID: id, Name: r.Name, Write: r.Write == 1, Operator: r.Operator, Expires: expires}), nil)
	})
}

// PutCeremony implements app.Store.
func (s AdminStore) PutCeremony(ctx context.Context, hash, data []byte, ttl time.Duration) error {
	return s.qw().PutCeremony(ctx, admingen.PutCeremonyParams{Hash: hash, Data: data, TtlSeconds: seconds(ttl)})
}

// TakeCeremony implements app.Store.
func (s AdminStore) TakeCeremony(ctx context.Context, hash []byte) ([]byte, bool, error) {
	rows, err := s.qw().TakeCeremony(ctx, hash)
	if err != nil || len(rows) == 0 {
		return nil, false, err
	}
	return rows[0], true, nil
}

// Client implements app.Store.
func (s AdminStore) Client(ctx context.Context, host, redirect string) (app.Client, bool, error) {
	rows, err := s.q().Client(ctx, admingen.ClientParams{Host: host, Redirect: redirect})
	if err != nil || len(rows) == 0 {
		return app.Client{}, false, err
	}
	r := rows[0]
	return app.Client{Host: r.Host, Redirect: r.Redirect, ClientID: r.ClientID, Secret: r.ClientSecret, AuthorizeURL: r.AuthorizeUrl,
		TokenURL: r.TokenUrl, RevokeURL: r.RevokeUrl, Scope: r.Scope, PKCE: r.Pkce == 1}, true, nil
}

// PutClient implements app.Store.
func (s AdminStore) PutClient(ctx context.Context, c app.Client) error {
	return s.qw().PutClient(ctx, admingen.PutClientParams{Host: c.Host, Redirect: c.Redirect, ClientID: c.ClientID, ClientSecret: c.Secret,
		AuthorizeUrl: c.AuthorizeURL, TokenUrl: c.TokenURL, RevokeUrl: c.RevokeURL, Scope: c.Scope, Pkce: boolInt(c.PKCE)})
}

// PutProof implements app.Store.
func (s AdminStore) PutProof(ctx context.Context, host, value string, ttl time.Duration) error {
	return s.qw().PutProof(ctx, admingen.PutProofParams{Host: host, Value: value, TtlSeconds: seconds(ttl)})
}

// Proof implements app.Store.
func (s AdminStore) Proof(ctx context.Context, host string) (string, bool, error) {
	rows, err := s.q().Proof(ctx, host)
	if err != nil || len(rows) == 0 {
		return "", false, err
	}
	return rows[0], true, nil
}

// Sweep implements app.Store.
func (s AdminStore) Sweep(ctx context.Context) error {
	q := s.qw()
	return errors.Join(q.SweepSessions(ctx), q.SweepCeremonies(ctx), q.SweepProofs(ctx), q.SweepInvitations(ctx), q.SweepTokens(ctx))
}

// Changes implements app.Store.
func (s AdminStore) Changes(ctx context.Context, c kernel.Changes) ([]kernel.Change, error) {
	at, id := untilParams(c.Until)
	rows, err := s.q().Changes(ctx, admingen.ChangesParams{Target: c.Target, UntilAt: at, UntilID: id, Lim: limitOf(c.Limit)})
	if err != nil {
		return nil, err
	}
	return changesOf(app.Module, rows, func(r admingen.AdminChange) changeRow { return changeRow(r) })
}
