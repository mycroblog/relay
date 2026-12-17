// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/app/intake/intaketest"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/recordlog/recordlogtest"
)

func TestIntakeStore(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d := dbtest.SQLite(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		intaketest.Store(t, d.Intake())
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		intaketest.Store(t, d.Intake())
	})
}

func TestLog(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d := dbtest.SQLite(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		recordlogtest.Log(t, d.Log(), dbtest.Rewind(t, d))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		recordlogtest.Log(t, d.Log(), dbtest.Rewind(t, d))
	})
	t.Run("batched", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		recordlogtest.Log(t, recordlog.NewBatcher(d.Log(), 100), dbtest.Rewind(t, d))
	})
}

func TestInbound(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d := dbtest.SQLite(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		recordlogtest.Inbound(t, d.Log(), d.Log(), dbtest.Rewind(t, d))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		recordlogtest.Inbound(t, d.Log(), d.Log(), dbtest.Rewind(t, d))
	})
}
