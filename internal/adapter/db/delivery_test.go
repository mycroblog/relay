// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/app/delivery/deliverytest"
)

func sqliteDelivery(t *testing.T) deliverytest.Env {
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return deliverytest.Env{Store: d.Delivery(), Log: d.Log(), Attributes: d.Attribute(), Rewind: func(t *testing.T, by time.Duration) {
		back := func(col string) string {
			return fmt.Sprintf("%s = strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %s, '-%.3f seconds')", col, col, by.Seconds())
		}
		for _, q := range []string{
			"UPDATE delivery_receivers SET " + back("next_try_at") + ", " + back("probing_until"),
			"UPDATE delivery_reservations SET " + back("send_at"),
		} {
			if _, err := d.Write.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
	}}
}

func postgresDelivery(t *testing.T) deliverytest.Env {
	d := dbtest.Postgres(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return deliverytest.Env{Store: d.Delivery(), Log: d.Log(), Attributes: d.Attribute(), Rewind: func(t *testing.T, by time.Duration) {
		for _, q := range []string{
			"UPDATE delivery_receivers SET next_try_at = next_try_at - make_interval(secs => $1), probing_until = probing_until - make_interval(secs => $1)",
			"UPDATE delivery_reservations SET send_at = send_at - make_interval(secs => $1)",
		} {
			if _, err := d.Pool.Exec(t.Context(), q, by.Seconds()); err != nil {
				t.Fatal(err)
			}
		}
	}}
}

func TestDeliveryStore(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { t.Parallel(); deliverytest.Store(t, sqliteDelivery) })
	t.Run("postgres", func(t *testing.T) { t.Parallel(); deliverytest.Store(t, postgresDelivery) })
}

func TestDelivery(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { t.Parallel(); deliverytest.Worker(t, sqliteDelivery) })
	t.Run("postgres", func(t *testing.T) { t.Parallel(); deliverytest.Worker(t, postgresDelivery) })
}
