// SPDX-License-Identifier: AGPL-3.0-only

package pubsub

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/mycroblog/relay/internal/adapter/wake"
)

// Transport carries wake-ups. One subscription that the processes share gives a wake-up to one of them; for what is
// told to all, a process makes a subscription of its own while it listens. One that a process left behind when it
// died expires by itself.
type Transport struct {
	c        *Client
	one, all *pubsub.Publisher
}

var _ wake.Transport = (*Transport)(nil)

// NewTransport returns the transport of the wake-ups.
func (c *Client) NewTransport() *Transport {
	t := &Transport{c: c, one: c.c.Publisher(c.topicName(c.wake())), all: c.c.Publisher(c.topicName(c.tell()))}
	for _, p := range []*pubsub.Publisher{t.one, t.all} {
		p.PublishSettings.DelayThreshold = time.Millisecond
	}
	return t
}

// Close sends what is left.
func (t *Transport) Close() { t.one.Stop(); t.all.Stop() }

// Publish implements wake.Transport.
func (t *Transport) Publish(ctx context.Context, m wake.Message) error {
	p := t.one
	if m.All {
		p = t.all
	}
	_, err := p.Publish(ctx, &pubsub.Message{Data: []byte(m.String())}).Get(ctx)
	return err
}

// Listen implements wake.Transport.
func (t *Transport) Listen(ctx context.Context, want []wake.Message, ready func(), got func(wake.Message)) error {
	var subs []string
	one, all := false, false
	for _, m := range want {
		one, all = one || !m.All, all || m.All
	}
	if one {
		subs = append(subs, t.c.subscriptionName(t.c.wake()))
	}
	if all {
		name := t.c.subscriptionName(t.c.tell() + "-" + strings.ToLower(rand.Text()))
		admin := t.c.c.SubscriptionAdminClient
		if _, err := admin.CreateSubscription(ctx, &pubsubpb.Subscription{
			Name: name, Topic: t.c.topicName(t.c.tell()), AckDeadlineSeconds: 10, MessageRetentionDuration: durationpb.New(wakeRetention),
			ExpirationPolicy: &pubsubpb.ExpirationPolicy{Ttl: durationpb.New(24 * time.Hour)},
		}); err != nil {
			return err
		}
		defer func() {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = admin.DeleteSubscription(dctx, &pubsubpb.DeleteSubscriptionRequest{Subscription: name}) // or it expires
		}()
		subs = append(subs, name)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]error, len(subs))
	var wg sync.WaitGroup
	for i, name := range subs {
		wg.Go(func() {
			defer cancel() // one that ends ends the other
			errs[i] = t.c.c.Subscriber(name).Receive(ctx, func(_ context.Context, m *pubsub.Message) {
				if w, ok := wake.ParseMessage(string(m.Data)); ok {
					got(w)
				}
				m.Ack()
			})
		})
	}
	ready()
	wg.Wait()
	return errors.Join(errs...)
}
