// SPDX-License-Identifier: AGPL-3.0-only

package wake_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/wake"
	port "github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/app/wake/waketest"
)

// join runs a bell over the transport until the test ends.
func join(t *testing.T, tr wake.Transport) port.Bell {
	r := wake.NewRemote(tr, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func TestRemote(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Postgres(t)
		waketest.Bells(t, func(t *testing.T) port.Bell { return join(t, wake.Postgres{Pool: db.Pool}) })
	})
	t.Run("nats", func(t *testing.T) {
		t.Parallel()
		prefix := brokertest.Name()
		waketest.Bells(t, func(t *testing.T) port.Bell { return join(t, wake.NATS{Conn: brokertest.NATS(t), Prefix: prefix}) })
	})
	t.Run("valkey", func(t *testing.T) {
		t.Parallel()
		prefix := brokertest.Name()
		waketest.Bells(t, func(t *testing.T) port.Bell {
			return join(t, wake.Valkey{Client: brokertest.Valkey(t), Prefix: prefix})
		})
	})
}
