// SPDX-License-Identifier: AGPL-3.0-only

package config_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/platform/config"
)

func TestLoadDefaults(t *testing.T) {
	c, err := config.Load([]string{"RELAY_HOST=relay.example", "RELAY_DATABASE=sqlite", "RELAY_DATABASE_URL=relay.db",
		"RELAY_KEY_FILE=key.pem", "PATH=/bin"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Roles, config.Roles) || c.Listen != ":8080" || c.Key.Source != config.KeyFile || c.AllowPrivateNetworks {
		t.Errorf("defaults: %+v", c)
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	_, err := config.Load([]string{"RELAY_HOST=Relay.Example:443", "RELAY_ROLES=intake,nope", "RELAY_DATABASE=mysql",
		"RELAY_KEY_SOURCE=env", "RELAY_SHUTDOWN_TIMEOUT=-1s", "RELAY_DATABSE_URL=typo"})
	var ce *config.Error
	if !errors.As(err, &ce) {
		t.Fatalf("got %v", err)
	}
	want := []string{"RELAY_HOST:", "RELAY_ROLES: unknown role", "RELAY_DATABASE: must be", "RELAY_DATABASE_URL: required",
		"RELAY_SHUTDOWN_TIMEOUT: must be positive", "RELAY_DATABSE_URL: unknown setting", "RELAY_KEY_PEM: required"}
	for _, w := range want {
		if !slices.ContainsFunc(ce.Problems, func(p string) bool { return strings.HasPrefix(p, w) }) {
			t.Errorf("missing %q in %q", w, ce.Problems)
		}
	}
	if len(ce.Problems) != len(want) {
		t.Errorf("problems: %q", ce.Problems)
	}
}

func TestLoadRoles(t *testing.T) {
	c, err := config.Load([]string{"RELAY_HOST=relay.example", "RELAY_DATABASE=postgres", "RELAY_DATABASE_URL=postgres://db/relay",
		"RELAY_KEY_FILE=k", "RELAY_ROLES=delivery, delivery,admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Roles, []config.Role{config.RoleDelivery, config.RoleAdmin}) || c.Has(config.RoleIntake) {
		t.Errorf("roles: %v", c.Roles)
	}
}

func TestLoadMaxConnections(t *testing.T) {
	for _, c := range []struct {
		database, url, v string
		want             int32
		problem          string
	}{
		{"postgres", "postgres://db/relay", "40", 40, ""},
		{"postgres", "postgres://db/relay?pool_max_conns=5", "", 0, ""},
		{"postgres", "postgres://db/relay?pool_max_conns=5", "40", 0, "not together with pool_max_conns"},
		{"postgres", "postgres://db/relay", "0", 0, "must be a whole number"},
		{"postgres", "postgres://db/relay", "many", 0, "must be a whole number"},
		{"sqlite", "relay.db", "40", 0, "only with RELAY_DATABASE=postgres"},
	} {
		got, err := config.Load([]string{"RELAY_HOST=relay.example", "RELAY_KEY_FILE=k", "RELAY_DATABASE=" + c.database,
			"RELAY_DATABASE_URL=" + c.url, "RELAY_DATABASE_MAX_CONNECTIONS=" + c.v})
		switch {
		case c.problem != "":
			if err == nil || !strings.Contains(err.Error(), "RELAY_DATABASE_MAX_CONNECTIONS: "+c.problem) {
				t.Errorf("%+v: %v", c, err)
			}
		case err != nil:
			t.Errorf("%+v: %v", c, err)
		case got.DatabaseMaxConnections != c.want:
			t.Errorf("%+v: got %d", c, got.DatabaseMaxConnections)
		}
	}
}
