// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"testing"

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
		signaturetest.Rotation(t, d.Rotation(), dbtest.Rewind(t, d))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		signaturetest.Rotation(t, d.Rotation(), dbtest.Rewind(t, d))
	})
}
