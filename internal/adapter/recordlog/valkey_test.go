// SPDX-License-Identifier: AGPL-3.0-only

package recordlog_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/recordlog"
	port "github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/recordlog/recordlogtest"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// unread is a log whose records can be read only when reads is set.
type unread struct {
	port.Log
	reads bool
}

func (u *unread) Read(ctx context.Context, partition int, after int64, limit int) ([]kernel.Record, error) {
	if !u.reads {
		return nil, errors.New("read from the database")
	}
	return u.Log.Read(ctx, partition, after, limit)
}

func valkeyLog(t *testing.T, c valkey.Client) (*recordlog.Valkey, *unread, func(time.Duration)) {
	d := dbtest.SQLite(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	u := &unread{Log: d.Log(), reads: true}
	l := &recordlog.Valkey{Log: u, Client: c, Prefix: brokertest.Name(), Logger: slog.New(slog.DiscardHandler)}
	rewind := dbtest.Rewind(t, d)
	return l, u, func(by time.Duration) {
		rewind(by)
		l.Prefix = brokertest.Name() // the records there have the times from before: what Valkey holds may vanish
	}
}

func TestValkey(t *testing.T) {
	l, _, rewind := valkeyLog(t, brokertest.Valkey(t))
	recordlogtest.Log(t, l, rewind)
}

// What Valkey lost comes from the database, and Valkey that is away does not stop the log.
func TestValkeyLoses(t *testing.T) {
	c := brokertest.Valkey(t)
	l, db, _ := valkeyLog(t, c)
	var in []kernel.Record
	for range 5 {
		in = append(in, kernel.Record{ID: "0190a000-0000-7000-8000-000000000001", Partition: 1, Kind: kernel.Create, Body: []byte("{}")})
	}
	if _, err := l.Append(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	db.reads = false
	if rs, err := l.Read(t.Context(), 1, 0, 10); err != nil || len(rs) != 5 {
		t.Fatal(len(rs), err)
	}
	// The third vanishes: the two before it, then the rest from the database.
	key := "{" + l.Prefix + ".log.1}.3"
	if n, err := c.Do(t.Context(), c.B().Del().Key(key).Build()).AsInt64(); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if rs, err := l.Read(t.Context(), 1, 0, 10); err != nil || len(rs) != 2 {
		t.Fatal(len(rs), err)
	}
	db.reads = true
	if rs, err := l.Read(t.Context(), 1, 2, 10); err != nil || len(rs) != 3 || rs[0].Position != 3 {
		t.Fatal(rs, err)
	}
	c.Close()
	if _, err := l.Append(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if rs, err := l.Read(t.Context(), 1, 0, 10); err != nil || len(rs) != 10 {
		t.Fatal(len(rs), err)
	}
}
