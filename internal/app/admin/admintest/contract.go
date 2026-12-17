// SPDX-License-Identifier: AGPL-3.0-only

// Package admintest is the contract test of the administration module's store: every adapter runs it.
package admintest

import (
	"bytes"
	"errors"
	"testing"
	"time"

	app "github.com/mycroblog/relay/internal/app/admin"
	"github.com/mycroblog/relay/internal/domain/admin"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
)

// Store runs the contract on an empty store. rewind moves back every time that the store holds, as if the duration had
// passed.
func Store(t *testing.T, s app.Store, rewind func(time.Duration)) {
	t.Run("operators", func(t *testing.T) { operators(t, s, rewind) })
	t.Run("sessions", func(t *testing.T) { sessions(t, s, rewind) })
	t.Run("tokens", func(t *testing.T) { tokens(t, s, rewind) })
	t.Run("ceremonies", func(t *testing.T) { ceremonies(t, s, rewind) })
	t.Run("servers", func(t *testing.T) { servers(t, s, rewind) })
}

func invite(t *testing.T, s app.Store, ttl time.Duration) []byte {
	t.Helper()
	_, hash := admin.NewSecret(admin.InvitationPrefix)
	if err := s.AddInvitation(kerneltest.Asked(t.Context(), "invitation.add"), app.Invitation{Hash: hash, Kind: app.InviteKind, Name: "Bob", By: "op-1"}, ttl); err != nil {
		t.Fatal(err)
	}
	return hash
}

func operators(t *testing.T, s app.Store, rewind func(time.Duration)) {
	ctx := t.Context()
	asked := kerneltest.Asked(ctx, "operator.add")
	alice := app.Operator{ID: "op-a", Name: "Alice", Handle: []byte("handle-a")}
	key := app.Passkey{ID: []byte("cred-a"), Operator: alice.ID, Name: "laptop", Data: []byte(`{"v":1}`)}
	if err := s.AddOperator(asked, []byte("unknown"), alice, &key, nil); !errors.Is(err, app.ErrInvitation) {
		t.Fatal(err)
	}
	inv := invite(t, s, time.Hour)
	if i, ok, err := s.Invitation(ctx, inv); err != nil || !ok || i.Name != "Bob" || i.Kind != app.InviteKind || i.By != "op-1" ||
		time.Until(i.Expires) < 50*time.Minute {
		t.Fatal(i, ok, err)
	}
	if err := s.AddOperator(asked, inv, alice, &key, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.AddOperator(asked, inv, app.Operator{ID: "op-x", Name: "X", Handle: []byte("x")}, nil, nil); !errors.Is(err, app.ErrInvitation) {
		t.Fatal("used twice:", err)
	}
	expired := invite(t, s, 10*time.Minute)
	rewind(11 * time.Minute)
	if _, ok, _ := s.Invitation(ctx, expired); ok {
		t.Fatal("an expired invitation")
	}
	if err := s.AddOperator(asked, expired, app.Operator{ID: "op-x", Name: "X", Handle: []byte("x")}, nil, nil); !errors.Is(err, app.ErrInvitation) {
		t.Fatal("expired:", err)
	}
	bob := app.Operator{ID: "op-b", Name: "Bob", Handle: []byte("handle-b")}
	id := app.Identity{Operator: bob.ID, Issuer: "https://idp.example", Subject: "sub-b"}
	if err := s.AddOperator(asked, invite(t, s, time.Hour), bob, nil, &id); err != nil {
		t.Fatal(err)
	}
	if all, err := s.Operators(ctx); err != nil || len(all) != 2 || all[0].ID != alice.ID || all[1].Name != "Bob" || all[0].Created.IsZero() {
		t.Fatal(all, err)
	}
	if o, ok, err := s.OperatorByHandle(ctx, []byte("handle-a")); err != nil || !ok || o.ID != alice.ID {
		t.Fatal(o, ok, err)
	}
	if o, ok, err := s.OperatorByIdentity(ctx, id.Issuer, id.Subject); err != nil || !ok || o.ID != bob.ID {
		t.Fatal(o, ok, err)
	}
	if _, ok, err := s.OperatorByIdentity(ctx, id.Issuer, "other"); ok || err != nil {
		t.Fatal(ok, err)
	}

	// Passkeys and identities.
	if p, ok, err := s.Passkey(ctx, key.ID); err != nil || !ok || p.Operator != alice.ID || p.Name != "laptop" || !p.Used.IsZero() {
		t.Fatal(p, ok, err)
	}
	if err := s.UsePasskey(ctx, key.ID, []byte(`{"v":2}`)); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := s.Passkey(ctx, key.ID); string(p.Data) != `{"v":2}` || p.Used.IsZero() {
		t.Fatal(p)
	}
	if err := s.RemovePasskey(kerneltest.Asked(ctx, "passkey.remove"), alice.ID, key.ID); !errors.Is(err, app.ErrLastLogin) {
		t.Fatal("removed the last login:", err)
	}
	phone := app.Passkey{ID: []byte("cred-a2"), Operator: alice.ID, Name: "phone", Data: []byte(`{}`)}
	if err := s.AddPasskey(kerneltest.Asked(ctx, "passkey.add"), phone); err != nil {
		t.Fatal(err)
	}
	if ps, err := s.Passkeys(ctx, alice.ID); err != nil || len(ps) != 2 {
		t.Fatal(ps, err)
	}
	if err := s.RemovePasskey(kerneltest.Asked(ctx, "passkey.remove"), bob.ID, key.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatal("removed another's:", err)
	}
	if err := s.RemovePasskey(kerneltest.Asked(ctx, "passkey.remove"), alice.ID, key.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveIdentity(kerneltest.Asked(ctx, "identity.remove"), bob.ID, id.Issuer, id.Subject); !errors.Is(err, app.ErrLastLogin) {
		t.Fatal(err)
	}
	other := app.Identity{Operator: bob.ID, Issuer: "https://idp.example", Subject: "sub-b2"}
	if err := s.AddIdentity(kerneltest.Asked(ctx, "identity.add"), other); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveIdentity(kerneltest.Asked(ctx, "identity.remove"), bob.ID, id.Issuer, id.Subject); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveIdentity(kerneltest.Asked(ctx, "identity.remove"), bob.ID, id.Issuer, id.Subject); !errors.Is(err, app.ErrNotFound) {
		t.Fatal(err)
	}
	if ids, err := s.Identities(ctx, bob.ID); err != nil || len(ids) != 1 || ids[0].Subject != "sub-b2" {
		t.Fatal(ids, err)
	}

	// Removing.
	if err := s.RemoveOperator(kerneltest.Asked(ctx, "operator.remove"), "none"); !errors.Is(err, app.ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.RemoveOperator(kerneltest.Asked(ctx, "operator.remove"), bob.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveOperator(kerneltest.Asked(ctx, "operator.remove"), alice.ID); !errors.Is(err, app.ErrLastOperator) {
		t.Fatal("removed the last:", err)
	}
	if _, ok, _ := s.OperatorByIdentity(ctx, other.Issuer, other.Subject); ok {
		t.Fatal("the identity stayed")
	}

	kerneltest.Changes(t, app.Module, s.Changes,
		kerneltest.Want{Action: "operator.remove", Target: "operator:op-b", Before: app.OperatorState{Name: "Bob"}},
		kerneltest.Want{Action: "identity.remove", Target: "operator:op-b", Before: app.LoginState{Issuer: id.Issuer, Subject: id.Subject}},
		kerneltest.Want{Action: "identity.add", Target: "operator:op-b", After: app.LoginState{Issuer: other.Issuer, Subject: other.Subject}},
		kerneltest.Want{Action: "passkey.remove", Target: "operator:op-a", Before: app.LoginState{Passkey: "laptop"}},
		kerneltest.Want{Action: "passkey.add", Target: "operator:op-a", After: app.LoginState{Passkey: "phone"}},
		kerneltest.Want{Action: "operator.add", Target: "operator:op-b", After: app.OperatorState{Name: "Bob", Invitation: app.InviteKind, InvitedBy: "op-1"}},
		kerneltest.Want{Action: "invitation.add", Target: "invitation", After: app.Invitation{Kind: app.InviteKind, Name: "Bob", By: "op-1"}},
		kerneltest.Want{Action: "invitation.add", Target: "invitation", After: app.Invitation{Kind: app.InviteKind, Name: "Bob", By: "op-1"}},
		kerneltest.Want{Action: "operator.add", Target: "operator:op-a", After: app.OperatorState{Name: "Alice", Invitation: app.InviteKind, InvitedBy: "op-1"}},
		kerneltest.Want{Action: "invitation.add", Target: "invitation", After: app.Invitation{Kind: app.InviteKind, Name: "Bob", By: "op-1"}},
	)
}

// operator adds an operator with a passkey, and returns them.
func operator(t *testing.T, s app.Store, id string) app.Operator {
	t.Helper()
	o := app.Operator{ID: id, Name: id, Handle: []byte("handle-" + id)}
	if err := s.AddOperator(t.Context(), invite(t, s, time.Hour), o, &app.Passkey{ID: []byte("cred-" + id), Operator: id, Name: "k", Data: []byte("{}")}, nil); err != nil {
		t.Fatal(err)
	}
	return o
}

func sessions(t *testing.T, s app.Store, rewind func(time.Duration)) {
	ctx := t.Context()
	o := operator(t, s, "op-s")
	operator(t, s, "op-s2")
	_, long := admin.NewSecret(admin.SessionPrefix)
	if err := s.AddSession(ctx, app.Session{Hash: long, Kind: admin.Operator, Operator: o.ID, Name: o.Name}, 24*time.Hour, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Session(ctx, long, 24*time.Hour)
	if err != nil || !ok || got.Kind != admin.Operator || got.Operator != o.ID || got.Name != o.Name || time.Until(got.Expires) < 23*time.Hour {
		t.Fatal(got, ok, err)
	}
	// Idle: a touch keeps it.
	_, idle := admin.NewSecret(admin.SessionPrefix)
	if err := s.AddSession(ctx, app.Session{Hash: idle, Kind: admin.Operator, Operator: o.ID, Name: o.Name}, 24*time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	rewind(40 * time.Minute)
	if _, ok, _ := s.Session(ctx, idle, time.Hour); !ok {
		t.Fatal("ended while used")
	}
	rewind(40 * time.Minute)
	if _, ok, _ := s.Session(ctx, idle, time.Hour); !ok {
		t.Fatal("a touch did not extend it")
	}
	rewind(61 * time.Minute)
	if _, ok, _ := s.Session(ctx, idle, time.Hour); ok {
		t.Fatal("idle and kept")
	}
	// A participant's administrator's: never past its life, whatever the touches.
	_, adm := admin.NewSecret(admin.SessionPrefix)
	if err := s.AddSession(ctx, app.Session{Hash: adm, Kind: admin.Admin, Host: "a.example", Name: "root"}, 2*time.Hour, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Session(ctx, adm, 24*time.Hour); !ok || got.Host != "a.example" || got.Operator != "" || got.Kind != admin.Admin {
		t.Fatal(got)
	}
	rewind(3 * time.Hour)
	if _, ok, _ := s.Session(ctx, adm, 24*time.Hour); ok {
		t.Fatal("past its life")
	}
	if err := s.RemoveSession(ctx, long); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Session(ctx, long, time.Hour); ok {
		t.Fatal("removed and kept")
	}
	// The operator's leave ends their sessions.
	_, last := admin.NewSecret(admin.SessionPrefix)
	if err := s.AddSession(ctx, app.Session{Hash: last, Kind: admin.Operator, Operator: o.ID, Name: o.Name}, time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveOperator(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Session(ctx, last, time.Hour); ok {
		t.Fatal("the session outlived the operator")
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
}

func tokens(t *testing.T, s app.Store, rewind func(time.Duration)) {
	ctx := t.Context()
	o := operator(t, s, "op-t")
	operator(t, s, "op-t2")
	secret, hash := admin.NewSecret(admin.TokenPrefix)
	tok := app.Token{ID: "tok-1", Hash: hash, Name: "cli", Write: true, Operator: o.ID, Expires: time.Now().Add(24 * time.Hour).Truncate(time.Second)}
	if err := s.AddToken(kerneltest.Asked(ctx, "token.add"), tok); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.TokenByHash(ctx, admin.Hash(secret))
	if err != nil || !ok || got.ID != tok.ID || !got.Write || got.Operator != o.ID || !got.Expires.Equal(tok.Expires) {
		t.Fatal(got, ok, err)
	}
	if list, err := s.Tokens(ctx); err != nil || len(list) != 1 || list[0].Used.IsZero() || list[0].Name != "cli" || list[0].Hash != nil {
		t.Fatal(list, err)
	}
	_, short1 := admin.NewSecret(admin.TokenPrefix)
	if err := s.AddToken(ctx, app.Token{ID: "tok-2", Hash: short1, Name: "x", Operator: o.ID, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	rewind(2 * time.Hour)
	if _, ok, _ := s.TokenByHash(ctx, short1); ok {
		t.Fatal("an expired token")
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.Tokens(ctx); len(list) != 1 {
		t.Fatal("the sweep kept an expired token", list)
	}
	if err := s.RemoveToken(kerneltest.Asked(ctx, "token.remove"), tok.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveToken(ctx, tok.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatal(err)
	}
	if _, ok, _ := s.TokenByHash(ctx, hash); ok {
		t.Fatal("removed and kept")
	}
	_, third := admin.NewSecret(admin.TokenPrefix)
	if err := s.AddToken(ctx, app.Token{ID: "tok-3", Hash: third, Name: "y", Operator: o.ID, Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveOperator(ctx, o.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.TokenByHash(ctx, third); ok {
		t.Fatal("the token outlived its operator")
	}
	state := app.TokenStateOf(tok)
	changes, err := s.Changes(ctx, kernelChanges("token:tok-1"))
	if err != nil || len(changes) != 2 || changes[0].Action != "token.remove" || changes[1].Action != "token.add" ||
		!bytes.Contains(changes[1].After, []byte(`"name":"cli"`)) || bytes.Contains(changes[1].After, hash) {
		t.Fatal(changes, err, state)
	}
}

func ceremonies(t *testing.T, s app.Store, rewind func(time.Duration)) {
	ctx := t.Context()
	_, h := admin.NewSecret(admin.CeremonyPrefix)
	if err := s.PutCeremony(ctx, h, []byte("data"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if d, ok, err := s.TakeCeremony(ctx, h); err != nil || !ok || string(d) != "data" {
		t.Fatal(d, ok, err)
	}
	if _, ok, _ := s.TakeCeremony(ctx, h); ok {
		t.Fatal("taken twice")
	}
	_, e := admin.NewSecret(admin.CeremonyPrefix)
	if err := s.PutCeremony(ctx, e, []byte("data"), time.Hour); err != nil {
		t.Fatal(err)
	}
	rewind(2 * time.Hour)
	if _, ok, _ := s.TakeCeremony(ctx, e); ok {
		t.Fatal("an expired ceremony")
	}
}

func servers(t *testing.T, s app.Store, rewind func(time.Duration)) {
	ctx := t.Context()
	c := app.Client{Host: "a.example", Redirect: "https://relay.example/cb", ClientID: "id", Secret: "not-a-secret", AuthorizeURL: "https://a.example/oauth/authorize", //nolint:gosec // a test's value
		TokenURL: "https://a.example/oauth/token", Scope: "profile", PKCE: true}
	if _, ok, err := s.Client(ctx, c.Host, c.Redirect); ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := s.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.ClientID, c.PKCE, c.RevokeURL = "id2", false, "https://a.example/oauth/revoke"
	if err := s.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.Client(ctx, c.Host, c.Redirect); err != nil || !ok || got != c {
		t.Fatal(got, ok, err)
	}
	if err := s.PutProof(ctx, "a.example", "v1", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.PutProof(ctx, "a.example", "v2", time.Hour); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := s.Proof(ctx, "a.example"); err != nil || !ok || v != "v2" {
		t.Fatal(v, ok, err)
	}
	rewind(2 * time.Hour)
	if _, ok, _ := s.Proof(ctx, "a.example"); ok {
		t.Fatal("an expired proof")
	}
}

func kernelChanges(target string) kernel.Changes { return kernel.Changes{Target: target, Limit: 10} }
