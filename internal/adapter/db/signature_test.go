// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/app/signature/signaturetest"
)

func TestSignatureStore(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d := dbtest.SQLite(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		signaturetest.Store(t, d.Signature())
		signaturetest.Schemes(t, d.Signature())
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		signaturetest.Store(t, d.Signature())
		signaturetest.Schemes(t, d.Signature())
	})
}

func TestRotationStore(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		d := dbtest.SQLite(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		signaturetest.Rotation(t, d.Rotation(), func(t *testing.T, by time.Duration) {
			q := fmt.Sprintf("UPDATE relay_key_switches SET next_at = strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', next_at, '-%.3f seconds')", by.Seconds())
			if _, err := d.Write.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		signaturetest.Rotation(t, d.Rotation(), func(t *testing.T, by time.Duration) {
			if _, err := d.Pool.Exec(t.Context(), "UPDATE relay_key_switches SET next_at = next_at - make_interval(secs => $1)", by.Seconds()); err != nil {
				t.Fatal(err)
			}
		})
	})
}
