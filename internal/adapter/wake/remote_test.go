// SPDX-License-Identifier: AGPL-3.0-only

package wake_test

import (
	"log/slog"
	"testing"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/wake"
	"github.com/mycroblog/relay/internal/app/wake/waketest"
)

func bell(tr wake.Transport) waketest.Bell { return wake.NewRemote(tr, slog.New(slog.DiscardHandler)) }

func TestRemote(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Postgres(t)
		waketest.Bells(t, func(t *testing.T) waketest.Bell { return bell(wake.Postgres{Pool: db.Pool}) })
	})
	t.Run("nats", func(t *testing.T) {
		t.Parallel()
		prefix := brokertest.Name()
		waketest.Bells(t, func(t *testing.T) waketest.Bell { return bell(wake.NATS{Conn: brokertest.NATS(t), Prefix: prefix}) })
	})
	t.Run("valkey", func(t *testing.T) {
		t.Parallel()
		prefix := brokertest.Name()
		waketest.Bells(t, func(t *testing.T) waketest.Bell {
			return bell(wake.Valkey{Client: brokertest.Valkey(t), Prefix: prefix})
		})
	})
}
