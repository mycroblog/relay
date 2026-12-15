// SPDX-License-Identifier: AGPL-3.0-only

package aws_test

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/sqs"

	"github.com/mycroblog/relay/internal/adapter/aws"
	"github.com/mycroblog/relay/internal/adapter/broker/brokertest"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/adapter/wake"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/recordlog/inlettest"
	port "github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/app/wake/waketest"
)

func load(t *testing.T) sdk.Config {
	t.Helper()
	brokertest.AWS(t)
	cfg, err := aws.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// oneReceive lets one receive at a time through. SQS gives nothing more of a group while a message of it is held, but
// moto gives two receives that come at the same moment messages of the same group.
type oneReceive struct {
	sdk.HTTPClient
	mu       sync.Mutex
	receives atomic.Int64
}

func (o *oneReceive) Do(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.Header.Get("X-Amz-Target"), ".ReceiveMessage") {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.receives.Add(1)
	}
	return o.HTTPClient.Do(r)
}

func TestInlet(t *testing.T) {
	cfg := load(t)
	one := &oneReceive{HTTPClient: awshttp.NewBuildableClient()}
	cfg.HTTPClient = one
	c := aws.New(cfg, aws.Options{Prefix: brokertest.Name(), Inlet: true})
	if err := c.Check(t.Context()); err == nil {
		t.Fatal("no queue, and nothing wrong")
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
	in, err := c.NewInlet(t.Context(), d.Log(), d.Log())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	inlettest.Inlet(t, d.Log(), recordlog.NewBatcher(in, 100), func(ctx context.Context, g *recordlog.Ingester) { c.Run(ctx, g, log) })
	if one.receives.Load() == 0 {
		t.Error("the receives were not told from the other requests")
	}
}

func TestWake(t *testing.T) {
	cfg := load(t)
	c := aws.New(cfg, aws.Options{Prefix: brokertest.Name(), Wake: true})
	for range 2 {
		if err := c.Apply(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	q := sqs.NewFromConfig(cfg)
	// A process that died an hour ago left its queue.
	dead, err := q.CreateQueue(t.Context(), &sqs.CreateQueueInput{QueueName: sdk.String(c.Prefix + "-tell-dead"),
		Tags: map[string]string{"relay-alive": strconv.FormatInt(time.Now().Add(-2*time.Hour).Unix(), 10)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("bells", func(t *testing.T) {
		waketest.Bells(t, func(t *testing.T) port.Bell {
			r := wake.NewRemote(c.NewTransport(), slog.New(slog.DiscardHandler))
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); r.Run(ctx) }()
			t.Cleanup(func() { cancel(); <-done })
			return r
		})
	})
	out, err := q.ListQueues(t.Context(), &sqs.ListQueuesInput{QueueNamePrefix: sdk.String(c.Prefix + "-tell-")})
	if err != nil || len(out.QueueUrls) != 0 {
		t.Fatalf("queues are left: %v (%s was dead) %v", out.QueueUrls, *dead.QueueUrl, err)
	}
}
