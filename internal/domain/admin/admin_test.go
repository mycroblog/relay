// SPDX-License-Identifier: AGPL-3.0-only

package admin

import (
	"strings"
	"testing"
	"time"
)

func TestMastodonAdministrator(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		// The owners and admins are what the servers of the interoperability tests return (test/interop, TestLogin).
		{"mastodon owner", `{"username":"poster","role":{"name":"Owner","permissions":"8388607"}}`, true},
		{"mastodon moderator", `{"username":"m","role":{"name":"Moderator","permissions":"1308"}}`, false},
		{"mastodon user", `{"username":"u","role":{"name":"","permissions":"65536"}}`, false},
		{"gotosocial admin", `{"username":"poster","role":{"name":"admin","permissions":"546033"}}`, true},
		{"number", `{"username":"poster","role":{"permissions":1}}`, true},
		{"akkoma admin", `{"username":"poster","pleroma":{"is_admin":true}}`, true},
		{"akkoma moderator", `{"username":"m","pleroma":{"is_admin":false,"is_moderator":true}}`, false},
		{"my owner", `{"username":"poster","permissions":["manage_reports","manage_roles","manage_settings"]}`, true},
		{"my moderator", `{"username":"m","permissions":["manage_reports","manage_accounts"]}`, false},
		{"nothing", `{"username":"u"}`, false},
	} {
		got, name, err := MastodonAdministrator([]byte(c.body))
		if err != nil || got != c.want || name == "" {
			t.Errorf("%s: %t %q %v", c.name, got, name, err)
		}
	}
	if _, _, err := MastodonAdministrator([]byte(`{"role":{"permissions":"x"}}`)); err == nil {
		t.Error("a broken permission passed")
	}
}

func TestMisskeyAdministrator(t *testing.T) {
	if ok, name, err := MisskeyAdministrator([]byte(`{"username":"root","isAdmin":true,"isModerator":true}`)); !ok || name != "root" || err != nil {
		t.Error(ok, name, err)
	}
	if ok, _, _ := MisskeyAdministrator([]byte(`{"username":"m","isAdmin":false,"isModerator":true}`)); ok {
		t.Error("a moderator")
	}
}

func TestPrincipal(t *testing.T) {
	op := Principal{Kind: Operator, ID: "1"}
	read := Principal{Kind: Token, ID: "t"}
	write := Principal{Kind: Token, ID: "t", Write: true}
	admin := Principal{Kind: Admin, Host: "a.example"}
	for _, c := range []struct {
		p     Principal
		host  string
		write bool
		ok    bool
	}{
		{op, "a.example", true, true},
		{write, "a.example", true, true},
		{read, "a.example", false, true},
		{read, "a.example", true, false},
		{admin, "a.example", true, true},
		{admin, "b.example", false, false},
		{Principal{Kind: Admin}, "", false, false},
	} {
		if err := c.p.Administers(c.host, c.write); (err == nil) != c.ok {
			t.Errorf("%+v on %s write %t: %v", c.p, c.host, c.write, err)
		}
	}
	if admin.Operates(false) == nil {
		t.Error("a participant's administrator operates the relay")
	}
}

func TestSecrets(t *testing.T) {
	a, h := NewSecret(TokenPrefix)
	b, _ := NewSecret(TokenPrefix)
	if a == b || !strings.HasPrefix(a, TokenPrefix) || len(a) < 50 || string(Hash(a)) != string(h) {
		t.Fatal(a, b)
	}
	now := time.Now()
	if e, err := TokenExpiry(now, 0); err != nil || !e.Equal(now.Add(TokenDefault)) {
		t.Fatal(e, err)
	}
	for _, ttl := range []time.Duration{time.Second, TokenMax + time.Hour, -time.Hour} {
		if _, err := TokenExpiry(now, ttl); err == nil {
			t.Error(ttl)
		}
	}
}

func TestProof(t *testing.T) {
	if ProofName("a.example") != "_mycroblog-relay.a.example" ||
		ProofURL("a.example", "relay.example") != "https://a.example/.well-known/mycroblog-relay/relay.example.txt" {
		t.Fatal()
	}
	if !ProofHolds([]string{"other", " v1\n"}, "v1") || ProofHolds([]string{"v12"}, "v1") || ProofHolds([]string{""}, "") {
		t.Fatal()
	}
	if Scope([]string{"read", "profile"}) != "profile" || Scope(nil) != "read:accounts" {
		t.Fatal()
	}
}
