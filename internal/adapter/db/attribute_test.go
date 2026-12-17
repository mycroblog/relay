// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/app/attribute/attributetest"
)

func sqliteAttribute(t *testing.T) attributetest.Env {
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return attributetest.Env{Store: d.Attribute(), Log: d.Log(), Rewind: dbtest.Rewind(t, d)}
}

func postgresAttribute(t *testing.T) attributetest.Env {
	d := dbtest.Postgres(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return attributetest.Env{Store: d.Attribute(), Log: d.Log(), Rewind: dbtest.Rewind(t, d)}
}

func TestAttributeStore(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { t.Parallel(); attributetest.Store(t, sqliteAttribute) })
	t.Run("postgres", func(t *testing.T) { t.Parallel(); attributetest.Store(t, postgresAttribute) })
}
