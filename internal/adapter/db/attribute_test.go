// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/app/attribute/attributetest"
)

func sqliteAttribute(t *testing.T) attributetest.Env {
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return attributetest.Env{Store: d.Attribute(), Log: d.Log(), Rewind: func(t *testing.T, by time.Duration) {
		back := func(col string) string {
			return fmt.Sprintf("%s = strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %s, '-%.3f seconds')", col, col, by.Seconds())
		}
		for _, q := range []string{
			"UPDATE attribute_fill SET " + back("leased_until") + " WHERE leased_until <> ''",
			"UPDATE attribute_entries SET " + back("expires_at"),
		} {
			if _, err := d.Write.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
	}}
}

func postgresAttribute(t *testing.T) attributetest.Env {
	d := dbtest.Postgres(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return attributetest.Env{Store: d.Attribute(), Log: d.Log(), Rewind: func(t *testing.T, by time.Duration) {
		for _, q := range []string{
			"UPDATE attribute_fill SET leased_until = leased_until - make_interval(secs => $1)",
			"UPDATE attribute_entries SET expires_at = expires_at - make_interval(secs => $1)",
		} {
			if _, err := d.Pool.Exec(t.Context(), q, by.Seconds()); err != nil {
				t.Fatal(err)
			}
		}
	}}
}

func TestAttributeStore(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { t.Parallel(); attributetest.Store(t, sqliteAttribute) })
	t.Run("postgres", func(t *testing.T) { t.Parallel(); attributetest.Store(t, postgresAttribute) })
}
