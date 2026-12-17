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
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// Rewind returns what moves every time that the database holds back by a duration. The stores compare them with the
// database's own clock (ADR-0003 §6), so that to them the duration has passed: no test has to wait for a term to end.
func Rewind(t testing.TB, db any) func(by time.Duration) {
	return func(by time.Duration) {
		t.Helper()
		ctx := context.Background()
		var err error
		switch d := db.(type) {
		case *sqlite.DB:
			err = rewindSQLite(ctx, d, by)
		case *postgres.DB:
			err = rewindPostgres(ctx, d, by)
		default:
			err = fmt.Errorf("a database of type %T", db)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// rewindSQLite knows a time by its form: the schema of SQLite has no type for it.
func rewindSQLite(ctx context.Context, d *sqlite.DB, by time.Duration) error {
	rows, err := d.Write.QueryContext(ctx, `SELECT m.name, c.name FROM sqlite_schema m, pragma_table_info(m.name) c
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND c.type = 'TEXT'`)
	if err != nil {
		return err
	}
	columns, err := pairs(rows.Next, rows.Scan, rows.Err)
	if err := errors.Join(err, rows.Close()); err != nil {
		return err
	}
	digits := func(n int) string { return strings.Repeat("[0-9]", n) }
	form := digits(4) + "-" + digits(2) + "-" + digits(2) + "T" + digits(2) + ":" + digits(2) + ":" + digits(2) + "." + digits(3) + "Z"
	tx, err := d.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, c := range columns {
		q := fmt.Sprintf(`UPDATE %s SET %s = strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %s, '-%.3f seconds') WHERE %s GLOB '%s'`, c[0], c[1], c[1], by.Seconds(), c[1], form) //nolint:gosec // the names are those of the schema
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return tx.Commit()
}

func rewindPostgres(ctx context.Context, d *postgres.DB, by time.Duration) error {
	rows, err := d.Pool.Query(ctx, `SELECT table_name, column_name FROM information_schema.columns
		WHERE table_schema = current_schema() AND data_type = 'timestamp with time zone'`)
	if err != nil {
		return err
	}
	columns, err := pairs(rows.Next, rows.Scan, rows.Err)
	rows.Close()
	if err != nil {
		return err
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, c := range columns {
		q := fmt.Sprintf(`UPDATE %s SET %s = %s - make_interval(secs => $1)`, c[0], c[1], c[1])
		if _, err := tx.Exec(ctx, q, by.Seconds()); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return tx.Commit(ctx)
}

func pairs(next func() bool, scan func(...any) error, failed func() error) (out [][2]string, err error) {
	for next() {
		var p [2]string
		if err := scan(&p[0], &p[1]); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, failed()
}
