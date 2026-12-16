// SPDX-License-Identifier: AGPL-3.0-only

package pubsub_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"google.golang.org/api/option"

	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/pubsub"
	"github.com/mycroblog/relay/internal/adapter/wake"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/recordlog/inlettest"
	port "github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/app/wake/waketest"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

func client(t *testing.T, o pubsub.Options) *pubsub.Client {
	t.Helper()
	o.Project, o.Region, _ = brokertest.PubSub(t)
	c, err := pubsub.New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// remove removes the topics and subscriptions of a test once it ends: in a project of one's own they would stay.
func remove(t *testing.T, prefix string) {
	t.Helper()
	project, region, real := brokertest.PubSub(t)
	var opts []option.ClientOption
	if real {
		opts = append(opts, option.WithEndpoint(region+"-pubsub.googleapis.com:443"))
	}
	c, err := sdk.NewClient(context.Background(), project, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		defer func() { _ = c.Close() }()
		for s, err := range c.SubscriptionAdminClient.ListSubscriptions(ctx, &pubsubpb.ListSubscriptionsRequest{Project: "projects/" + project}).All() {
			if err != nil {
				t.Error(err)
				break
			}
			if strings.Contains(s.Name, "/subscriptions/"+prefix+"-") {
				if err := c.SubscriptionAdminClient.DeleteSubscription(ctx, &pubsubpb.DeleteSubscriptionRequest{Subscription: s.Name}); err != nil {
					t.Error(err)
				}
			}
		}
		for s, err := range c.TopicAdminClient.ListTopics(ctx, &pubsubpb.ListTopicsRequest{Project: "projects/" + project}).All() {
			if err != nil {
				t.Error(err)
				break
			}
			if strings.Contains(s.Name, "/topics/"+prefix+"-") {
				if err := c.TopicAdminClient.DeleteTopic(ctx, &pubsubpb.DeleteTopicRequest{Topic: s.Name}); err != nil {
					t.Error(err)
				}
			}
		}
	})
}

func TestInlet(t *testing.T) {
	c := client(t, pubsub.Options{Prefix: brokertest.Name(), Inlet: true})
	remove(t, c.Prefix)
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
	remove(t, o.Prefix)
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
	account := "push@relay-test.iam.gserviceaccount.com"
	if _, _, real := brokertest.PubSub(t); real {
		if account = os.Getenv("RELAY_CLOUD_PUBSUB_SERVICE_ACCOUNT"); account == "" {
			t.Skip("RELAY_CLOUD_PUBSUB_SERVICE_ACCOUNT is not set")
		}
	}
	push := &pubsub.Push{Records: "https://relay.example/push/records", Wake: "https://relay.example/push/wake", ServiceAccount: account, Audience: "relay"}
	o := pubsub.Options{Prefix: brokertest.Name(), Inlet: true, Wake: true}
	remove(t, o.Prefix)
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

// taker is the side of the log that keeps the order in which the records came, or holds them when it is nil.
type taker struct {
	recordlog.Inbound
	mu    sync.Mutex
	order *[]string
	held  chan struct{}
}

func (k *taker) AppendOnce(ctx context.Context, rs []kernel.Record) ([]kernel.Record, error) {
	if k.order == nil {
		select {
		case k.held <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, r := range rs {
		if !slices.Contains(*k.order, r.ID) {
			*k.order = append(*k.order, r.ID)
		}
	}
	return rs, nil
}

// TestOrderWhenAProcessGoes: what a process had taken and not answered for comes to another before what was published
// after it (ADR-0002 §6). The emulator does not keep this; the service says that it does.
func TestOrderWhenAProcessGoes(t *testing.T) {
	if _, _, real := brokertest.PubSub(t); !real && os.Getenv("RELAY_TEST_PUBSUB_ORDER") == "" {
		t.Skip("the emulator does not keep the order when a process goes")
	}
	for _, how := range []string{"killed", "stopped"} {
		t.Run(how, func(t *testing.T) {
			o := pubsub.Options{Prefix: brokertest.Name(), Inlet: true}
			remove(t, o.Prefix)
			c, goes := client(t, o), client(t, o)
			if err := c.Apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			in := c.NewInlet(nil)
			defer in.Close()
			var want []string
			publish := func() {
				r := kernel.Record{ID: fmt.Sprintf("0190a000-0000-7000-8000-%012d", len(want)), Kind: kernel.Create, Actor: "https://a.example/users/1",
					Activity: fmt.Sprintf("https://a.example/%d", len(want)), Sender: "a.example", Body: []byte("{}")}
				if _, err := in.Append(t.Context(), []kernel.Record{r}); err != nil {
					t.Fatal(err)
				}
				want = append(want, r.ID)
			}
			log := slog.New(slog.DiscardHandler)
			run := func(ctx context.Context, c *pubsub.Client, k *taker) {
				g, err := recordlog.NewIngester(k, nil, 100, log)
				if err != nil {
					t.Error(err)
					return
				}
				c.Run(ctx, g, log)
			}
			for range 4 {
				publish()
			}
			first, stop := context.WithCancel(context.Background())
			defer stop()
			holds := &taker{held: make(chan struct{}, 1)}
			go run(first, goes, holds)
			select {
			case <-holds.held:
			case <-time.After(time.Minute):
				t.Fatal("nothing came")
			}
			var got []string
			takes := &taker{order: &got}
			second, end := context.WithCancel(context.Background())
			var running sync.WaitGroup
			defer running.Wait()
			defer end()
			running.Go(func() { run(second, c, takes) })
			for n := range 8 {
				if n == 4 {
					if how == "killed" {
						_ = goes.Close() // nothing is given back
					} else {
						stop()
					}
				}
				publish()
				time.Sleep(200 * time.Millisecond)
			}
			for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
				takes.mu.Lock()
				n := len(got)
				takes.mu.Unlock()
				if n == len(want) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%d records of %d came", n, len(want))
				}
			}
			takes.mu.Lock()
			defer takes.mu.Unlock()
			if !slices.Equal(got, want) {
				t.Fatalf("the order is lost:\n%v\n%v", got, want)
			}
		})
	}
}
