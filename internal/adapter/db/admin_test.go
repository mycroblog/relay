// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/app/admin/admintest"
)

func TestAdminStore(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d := dbtest.SQLite(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		admintest.Store(t, d.Admin(), dbtest.Rewind(t, d))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		admintest.Store(t, d.Admin(), dbtest.Rewind(t, d))
	})
}

func TestAdminService(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d := dbtest.SQLite(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		admintest.Service(t, d.Admin())
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		admintest.Service(t, d.Admin())
	})
}
