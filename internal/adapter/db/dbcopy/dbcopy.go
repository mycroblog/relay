// SPDX-License-Identifier: AGPL-3.0-only

// Package dbcopy copies the whole state of a relay from SQLite to PostgreSQL (ADR-0002 §9).
package dbcopy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mycroblog/relay/internal/adapter/db/postgres"
	"github.com/mycroblog/relay/internal/adapter/db/sqlite"
)

// ErrNotEmpty means that the database to copy into holds something.
var ErrNotEmpty = errors.New("the PostgreSQL database is not empty")

// Not copied: what each database says of itself, and the processes that run on it.
var skipped = []string{"schema_state", "processes"}

type column struct {
	name, kind string
	identity   bool
}

type table struct {
	name    string
	columns []column
}

// Copy copies every row in one transaction, and returns how many. Both have the schema of this version, nothing
// writes to from, and to is empty.
func Copy(ctx context.Context, from *sqlite.DB, to *postgres.DB) (rows int64, err error) {
	// One transaction reads all, so that the tables belong together.
	src, err := from.Read.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = src.Rollback() }()
	err = pgx.BeginFunc(ctx, to.Pool, func(tx pgx.Tx) error {
		ts, err := tables(ctx, tx)
		if err != nil {
			return err
		}
		if err := sameTables(ctx, src, ts); err != nil {
			return err
		}
		for _, t := range ts {
			var any bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM "+pgx.Identifier{t.name}.Sanitize()+")").Scan(&any); err != nil {
				return err
			}
			if any {
				return fmt.Errorf("%w: %s has rows", ErrNotEmpty, t.name)
			}
		}
		for _, t := range ts {
			n, err := t.copy(ctx, src, tx)
			if err != nil {
				return fmt.Errorf("table %s: %w", t.name, err)
			}
			rows += n
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return rows, nil
}

// tables lists the tables of PostgreSQL, each after those that it refers to.
func tables(ctx context.Context, tx pgx.Tx) ([]table, error) {
	rows, err := tx.Query(ctx, `SELECT c.table_name::text, c.column_name::text, c.data_type::text, c.is_identity = 'YES'
FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
WHERE c.table_schema = current_schema() AND t.table_type = 'BASE TABLE' ORDER BY c.table_name, c.ordinal_position`)
	if err != nil {
		return nil, err
	}
	var all []table
	var name string
	var c column
	if _, err := pgx.ForEachRow(rows, []any{&name, &c.name, &c.kind, &c.identity}, func() error {
		if slices.Contains(skipped, name) {
			return nil
		}
		if len(all) == 0 || all[len(all)-1].name != name {
			all = append(all, table{name: name})
		}
		t := &all[len(all)-1]
		t.columns = append(t.columns, c)
		return nil
	}); err != nil {
		return nil, err
	}
	refs := map[string][]string{}
	rows, err = tx.Query(ctx, `SELECT a.relname::text, b.relname::text FROM pg_constraint f JOIN pg_class a ON a.oid = f.conrelid
JOIN pg_class b ON b.oid = f.confrelid WHERE f.contype = 'f' AND f.connamespace = current_schema()::regnamespace AND a.oid <> b.oid`)
	if err != nil {
		return nil, err
	}
	var to string
	if _, err := pgx.ForEachRow(rows, []any{&name, &to}, func() error { refs[name] = append(refs[name], to); return nil }); err != nil {
		return nil, err
	}
	var out []table
	for len(all) > 0 {
		i := slices.IndexFunc(all, func(t table) bool {
			return !slices.ContainsFunc(all, func(o table) bool { return slices.Contains(refs[t.name], o.name) })
		})
		if i < 0 {
			return nil, errors.New("the tables refer to each other in a circle")
		}
		out = append(out, all[i])
		all = slices.Delete(all, i, i+1)
	}
	return out, nil
}

// sameTables checks that nothing of SQLite would be left behind.
func sameTables(ctx context.Context, src *sql.Tx, ts []table) error {
	rows, err := src.QueryContext(ctx, `SELECT m.name, c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c
WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY m.name, c.cid`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var a, b []string
	for rows.Next() {
		var t, c string
		if err := rows.Scan(&t, &c); err != nil {
			return err
		}
		if !slices.Contains(skipped, t) {
			a = append(a, t+"."+c)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, t := range ts {
		for _, c := range t.columns {
			b = append(b, t.name+"."+c.name)
		}
	}
	slices.Sort(a)
	slices.Sort(b)
	if !slices.Equal(a, b) {
		return errors.New("the two databases do not have the same tables; run `relay schema apply` on both")
	}
	return nil
}

func (t table) copy(ctx context.Context, src *sql.Tx, tx pgx.Tx) (int64, error) {
	names := make([]string, len(t.columns))
	quoted := make([]string, len(t.columns))
	for i, c := range t.columns {
		names[i], quoted[i] = c.name, `"`+c.name+`"`
	}
	rows, err := src.QueryContext(ctx, "SELECT "+strings.Join(quoted, ", ")+` FROM "`+t.name+`"`) //nolint:gosec // G202: names of our own schema
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	values := make([]any, len(t.columns))
	into := make([]any, len(t.columns))
	for i := range into {
		into[i] = &values[i]
	}
	n, err := tx.CopyFrom(ctx, pgx.Identifier{t.name}, names, pgx.CopyFromFunc(func() ([]any, error) {
		if !rows.Next() {
			return nil, rows.Err()
		}
		if err := rows.Scan(into...); err != nil {
			return nil, err
		}
		out := make([]any, len(values))
		for i, v := range values {
			if out[i], err = convert(v, t.columns[i].kind); err != nil {
				return nil, fmt.Errorf("%s: %w", t.columns[i].name, err)
			}
		}
		return out, nil
	}))
	if err != nil {
		return 0, err
	}
	for _, c := range t.columns {
		if !c.identity {
			continue
		}
		// The ids go on after the last that was ever given, also when its row is gone.
		var last int64
		err := src.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", t.name).Scan(&last)
		if errors.Is(err, sql.ErrNoRows) || err == nil && last == 0 {
			continue
		}
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, "SELECT setval(pg_get_serial_sequence($1, $2), $3)", t.name, c.name, last); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// convert makes a value of SQLite one of the type of PostgreSQL.
func convert(v any, kind string) (any, error) {
	if v == nil {
		return nil, nil
	}
	wrong := fmt.Errorf("a %T for a %s", v, kind)
	switch kind {
	case "text":
		if s, ok := v.(string); ok {
			return s, nil
		}
	case "bytea":
		if b, ok := v.([]byte); ok {
			return b, nil
		}
	case "smallint", "integer", "bigint":
		if n, ok := v.(int64); ok {
			return n, nil
		}
	case "boolean":
		if n, ok := v.(int64); ok {
			return n != 0, nil
		}
	case "uuid":
		if s, ok := v.(string); ok {
			id, err := uuid.Parse(s)
			return pgtype.UUID{Bytes: id, Valid: true}, err
		}
	case "timestamp with time zone":
		s, ok := v.(string)
		if !ok {
			return nil, wrong
		}
		if s == "" { // before every time
			return pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}, nil
		}
		return time.Parse(time.RFC3339Nano, s)
	}
	return nil, wrong
}
