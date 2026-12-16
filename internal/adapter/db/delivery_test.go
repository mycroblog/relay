// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/recordlog"
	app "github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/app/delivery/deliverytest"
)

func sqliteDelivery(t *testing.T) deliverytest.Env {
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return deliverytest.Env{Width: app.SingleWidth, Store: d.Delivery(), Log: d.Log(), Attributes: d.Attribute(), Rewind: func(t *testing.T, by time.Duration) {
		back := func(col string) string {
			return fmt.Sprintf("%s = strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ', %s, '-%.3f seconds')", col, col, by.Seconds())
		}
		for _, q := range []string{
			"UPDATE delivery_receivers SET " + back("next_try_at") + ", " + back("probing_until"),
			"UPDATE delivery_failing SET " + back("next_try_at"),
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
	return deliverytest.Env{Width: app.DefaultWidth, Store: d.Delivery(), Log: d.Log(), Attributes: d.Attribute(), Rewind: func(t *testing.T, by time.Duration) {
		for _, q := range []string{
			"UPDATE delivery_receivers SET next_try_at = next_try_at - make_interval(secs => $1), probing_until = probing_until - make_interval(secs => $1)",
			"UPDATE delivery_failing SET next_try_at = next_try_at - make_interval(secs => $1)",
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
	// The log outside the database: the delivery sees no difference (ADR-0002 §3).
	t.Run("nats", func(t *testing.T) {
		t.Parallel()
		deliverytest.Worker(t, func(t *testing.T) deliverytest.Env {
			e := sqliteDelivery(t)
			l, err := recordlog.NewNATS(brokertest.NATS(t), brokertest.Name(), 1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { brokertest.RemoveStreams(t, l.Prefix()) })
			if _, err := l.Apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			e.Log = l
			return e
		})
	})
	t.Run("valkey", func(t *testing.T) {
		t.Parallel()
		deliverytest.Worker(t, func(t *testing.T) deliverytest.Env {
			e := sqliteDelivery(t)
			e.Log = &recordlog.Valkey{Log: e.Log, Client: brokertest.Valkey(t), Prefix: brokertest.Name(), Logger: dbtest.Logger(t)}
			return e
		})
	})
}
