// SPDX-License-Identifier: AGPL-3.0-only

// Package dbtest gives tests a new, empty database of each dialect.
//
// PostgreSQL comes from RELAY_TEST_POSTGRES_URL, a server where the test may create databases; `task test`
// starts one. Without it, the PostgreSQL half of a test fails, unless RELAY_TEST_SKIP_POSTGRES=1 says to skip
// it: a contract test that passes on one dialect only proves nothing about the other (NFR-PORT-4).
package dbtest

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mycroblog/relay/internal/adapter/db/postgres"
	"github.com/mycroblog/relay/internal/adapter/db/sqlite"
)

// SQLite opens a new database file in the test's directory.
func SQLite(t testing.TB) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// PostgresURL creates a new database and returns its URL. The database is dropped when the test ends.
func PostgresURL(t testing.TB) string {
	t.Helper()
	base := os.Getenv("RELAY_TEST_POSTGRES_URL")
	if base == "" {
		if os.Getenv("RELAY_TEST_SKIP_POSTGRES") == "1" {
			t.Skip("RELAY_TEST_SKIP_POSTGRES=1")
		}
		t.Fatal("RELAY_TEST_POSTGRES_URL is not set; run the tests with `task test`, or set RELAY_TEST_SKIP_POSTGRES=1")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	name := "relay_test_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, base)
		if err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
			_ = c.Close(ctx)
		}
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// Postgres opens a new database.
func Postgres(t testing.TB) *postgres.DB {
	t.Helper()
	db, err := postgres.Open(context.Background(), PostgresURL(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// Logger discards what it is given unless the test runs with -v.
func Logger(t testing.TB) *slog.Logger {
	if testing.Verbose() {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.DiscardHandler)
}
