// SPDX-License-Identifier: AGPL-3.0-only

package recordlog_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/recordlog"
	port "github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/recordlog/recordlogtest"
)

// natsLog returns a log of its own in NATS.
func natsLog(t *testing.T) *recordlog.NATS {
	l, err := recordlog.NewNATS(brokertest.NATS(t), brokertest.Name(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Check(t.Context()); err == nil {
		t.Fatal("no streams, and nothing wrong")
	}
	id, err := l.Apply(t.Context())
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	t.Cleanup(func() { brokertest.RemoveStreams(t, l.Prefix()) })
	if again, err := l.Apply(t.Context()); err != nil || again != id {
		t.Fatal(again, err)
	}
	if checked, err := l.Check(t.Context()); err != nil || checked != id {
		t.Fatal(checked, err)
	}
	return l
}

func TestNATS(t *testing.T) {
	recordlogtest.Log(t, natsLog(t), nil)
}

func TestNATSBatched(t *testing.T) {
	recordlogtest.Log(t, port.NewBatcher(natsLog(t), 100), nil)
}

func dbLog(t *testing.T, postgres bool) port.Movable {
	if postgres {
		d := dbtest.Postgres(t)
		if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
			t.Fatal(err)
		}
		return d.Log()
	}
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	return d.Log()
}

func TestMove(t *testing.T) {
	t.Run("sqlite to nats", func(t *testing.T) { t.Parallel(); recordlogtest.Move(t, dbLog(t, false), natsLog(t)) })
	t.Run("nats to sqlite", func(t *testing.T) { t.Parallel(); recordlogtest.Move(t, natsLog(t), dbLog(t, false)) })
	t.Run("postgres to nats", func(t *testing.T) { t.Parallel(); recordlogtest.Move(t, dbLog(t, true), natsLog(t)) })
	t.Run("nats to postgres", func(t *testing.T) { t.Parallel(); recordlogtest.Move(t, natsLog(t), dbLog(t, true)) })
}
