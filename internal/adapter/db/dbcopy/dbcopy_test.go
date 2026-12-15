// SPDX-License-Identifier: AGPL-3.0-only

package dbcopy_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mycroblog/relay/internal/adapter/db/dbcopy"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
)

// The values that the checks of the columns allow, where they allow few.
var allowed = map[string]any{
	"remote_keys.format": "pem", "peer_schemes.scheme": "rfc9421", "participation_settings.join_mode": "open", "participants.method": "litepub",
	"participants.approval": "accepted", "participants.delivery": "delivering", "participant_responses.kind": "Undo",
	"intake_activities.state": "taken", "intake_marks.kind": "relayed-post", "attribute_fill.leased_until": "",
}

// TestCopy fills every column of every table of SQLite, and reads the same in PostgreSQL.
func TestCopy(t *testing.T) {
	ctx := t.Context()
	from, to := dbtest.SQLite(t), dbtest.Postgres(t)
	if err := errors.Join(from.ApplySchema(ctx, dbtest.Logger(t), false), to.ApplySchema(ctx, dbtest.Logger(t), false)); err != nil {
		t.Fatal(err)
	}
	type col struct{ table, name, kind string }
	rows, err := to.Pool.Query(ctx, `SELECT table_name::text, column_name::text, data_type::text FROM information_schema.columns
WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	cols, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c col, err error) { err = r.Scan(&c.table, &c.name, &c.kind); return c, err })
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 15, 1, 2, 3, 456e6, time.UTC)
	id := uuid.NewString()
	value := func(c col) any {
		if v, ok := allowed[c.table+"."+c.name]; ok {
			return v
		}
		switch c.kind {
		case "text":
			return "é'\n" // the references hold: every table has it
		case "bytea":
			return []byte{0, 255, 1}
		case "uuid":
			return id
		case "timestamp with time zone":
			return when.Format(time.RFC3339Nano)
		}
		return int64(1)
	}
	conn, err := from.Write.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = 0"); err != nil {
		t.Fatal(err)
	}
	var tables []string
	by := map[string][]col{}
	for _, c := range cols {
		if c.table == "schema_state" || c.table == "processes" {
			continue
		}
		if by[c.table] == nil {
			tables = append(tables, c.table)
		}
		by[c.table] = append(by[c.table], c)
	}
	for _, n := range tables {
		var names []string
		var vs []any
		for _, c := range by[n] {
			names, vs = append(names, `"`+c.name+`"`), append(vs, value(c))
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf(`INSERT INTO "%s" (%s) VALUES (?%s)`, n, strings.Join(names, ","), strings.Repeat(",?", len(vs)-1)), vs...); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	// The last id of a row that is gone is not given again.
	if _, err := conn.ExecContext(ctx, "UPDATE sqlite_sequence SET seq = 41 WHERE name = 'delivery_changes'"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		t.Fatal(err)
	}

	n, err := dbcopy.Copy(ctx, from, to)
	if err != nil || n != int64(len(tables)) {
		t.Fatalf("%d rows of %d: %v", n, len(tables), err)
	}
	for _, n := range tables {
		for _, c := range by[n] {
			var got string
			want := ""
			switch v := value(c).(type) {
			case string:
				want = v
				if c.kind == "timestamp with time zone" {
					want = "2026-12-15 01:02:03.456+00"
					if v == "" {
						want = "-infinity"
					}
				}
			case []byte:
				want = fmt.Sprintf(`\x%x`, v)
			case int64:
				want = "1"
				if c.kind == "boolean" {
					want = "true"
				}
			}
			q := fmt.Sprintf(`SELECT (%s)::text FROM %s`, pgx.Identifier{c.name}.Sanitize(), pgx.Identifier{n}.Sanitize())
			if c.kind == "timestamp with time zone" && want != "-infinity" {
				q = fmt.Sprintf(`SELECT (%s AT TIME ZONE 'UTC')::text || '+00' FROM %s`, pgx.Identifier{c.name}.Sanitize(), pgx.Identifier{n}.Sanitize())
			}
			if err := to.Pool.QueryRow(ctx, q).Scan(&got); err != nil || got != want {
				t.Errorf("%s.%s: %q, not %q (%v)", n, c.name, got, want, err)
			}
		}
	}
	var next int64
	if err := to.Pool.QueryRow(ctx, "SELECT nextval(pg_get_serial_sequence('delivery_changes', 'id'))").Scan(&next); err != nil || next != 42 {
		t.Errorf("the next id is %d: %v", next, err)
	}
	if _, err := dbcopy.Copy(ctx, from, to); !errors.Is(err, dbcopy.ErrNotEmpty) {
		t.Errorf("copied over what is there: %v", err)
	}
}
