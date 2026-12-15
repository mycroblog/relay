// SPDX-License-Identifier: AGPL-3.0-only

package pubsub_test

import (
	"context"
	"log/slog"
	"testing"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/pubsub"
	"github.com/mycroblog/relay/internal/adapter/wake"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/recordlog/inlettest"
	port "github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/app/wake/waketest"
)

func client(t *testing.T, o pubsub.Options) *pubsub.Client {
	t.Helper()
	brokertest.PubSub(t)
	o.Project = "relay-test"
	c, err := pubsub.New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestInlet(t *testing.T) {
	c := client(t, pubsub.Options{Prefix: brokertest.Name(), Inlet: true})
	if err := c.Check(t.Context()); err == nil {
		t.Fatal("no topics, and nothing wrong")
	}
	for range 2 {
		if err := c.Apply(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	d := dbtest.Postgres(t)
	if err := d.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	in := c.NewInlet(d.Log())
	defer in.Close()
	log := slog.New(slog.DiscardHandler)
	inlettest.Inlet(t, d.Log(), recordlog.NewBatcher(in, 100), func(ctx context.Context, g *recordlog.Ingester) { c.Run(ctx, g, log) })
}

func TestWake(t *testing.T) {
	o := pubsub.Options{Prefix: brokertest.Name(), Wake: true}
	if err := client(t, o).Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	waketest.Bells(t, func(t *testing.T) port.Bell {
		tr := client(t, o).NewTransport()
		r := wake.NewRemote(tr, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); r.Run(ctx) }()
		t.Cleanup(func() { cancel(); <-done; tr.Close() })
		return r
	})
}

func TestPush(t *testing.T) {
	push := &pubsub.Push{Records: "https://relay.example/push/records", Wake: "https://relay.example/push/wake", ServiceAccount: "push@relay-test.iam.gserviceaccount.com", Audience: "relay"}
	o := pubsub.Options{Prefix: brokertest.Name(), Inlet: true, Wake: true}
	pulls := client(t, o)
	if err := pulls.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	o.Push = push
	pushes := client(t, o)
	if err := pushes.Check(t.Context()); err == nil {
		t.Fatal("the subscriptions do not push yet")
	}
	if err := pushes.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := pulls.Check(t.Context()); err == nil {
		t.Fatal("the subscriptions push")
	}
}
