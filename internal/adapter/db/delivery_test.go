// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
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
	return deliverytest.Env{Width: app.SingleWidth, Store: d.Delivery(), Log: d.Log(), Attributes: d.Attribute(), Rewind: dbtest.Rewind(t, d)}
}

func postgresDelivery(t *testing.T) deliverytest.Env {
	d := dbtest.Postgres(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return deliverytest.Env{Width: app.DefaultWidth, Store: d.Delivery(), Log: d.Log(), Attributes: d.Attribute(), Rewind: dbtest.Rewind(t, d)}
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
			e.Log, e.Stamped = l, true
			return e
		})
	})
	t.Run("valkey", func(t *testing.T) {
		t.Parallel()
		deliverytest.Worker(t, func(t *testing.T) deliverytest.Env {
			e := sqliteDelivery(t)
			l := &recordlog.Valkey{Log: e.Log, Client: brokertest.Valkey(t), Prefix: brokertest.Name(), Logger: dbtest.Logger(t)}
			rewind := e.Rewind
			e.Log, e.Rewind = l, func(by time.Duration) {
				rewind(by)
				l.Prefix = brokertest.Name() // the records there have the times from before: what Valkey holds may vanish
			}
			return e
		})
	})
}
