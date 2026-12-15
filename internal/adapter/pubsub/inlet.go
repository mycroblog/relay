// SPDX-License-Identifier: AGPL-3.0-only

package pubsub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"cloud.google.com/go/pubsub/v2"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Inlet is the log whose records go through Pub/Sub on their way to the database (ADR-0002 §6).
type Inlet struct {
	recordlog.Log // in the database
	c             *Client
	p             *pubsub.Publisher
}

var _ recordlog.Log = (*Inlet)(nil)

// NewInlet returns the inlet of the log.
func (c *Client) NewInlet(l recordlog.Log) *Inlet {
	p := c.c.Publisher(c.topicName(c.records()))
	p.EnableMessageOrdering = true
	// The records that arrive together come in one call already.
	p.PublishSettings.DelayThreshold = time.Millisecond
	p.PublishSettings.Timeout = recordlog.AppendTimeout
	return &Inlet{Log: l, c: c, p: p}
}

// Close sends what is left.
func (i *Inlet) Close() { i.p.Stop() }

// Append implements recordlog.Log: the records are in Pub/Sub when it returns, and have no position yet.
func (i *Inlet) Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	results := make([]*pubsub.PublishResult, len(records))
	data := make([][]byte, len(records))
	for n, r := range records {
		b, err := recordlog.Encode(r)
		if err != nil {
			return nil, err
		}
		data[n] = b
	}
	for n, r := range records {
		results[n] = i.p.Publish(ctx, &pubsub.Message{Data: data[n], OrderingKey: recordlog.OrderOf(r)})
	}
	var errs []error
	for n, res := range results {
		if _, err := res.Get(ctx); err != nil {
			errs = append(errs, err)
			// After a failure the author's next records wait for this: the sender of the one that failed is told.
			defer i.p.ResumePublish(recordlog.OrderOf(records[n]))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("pubsub: %w", err)
	}
	return slices.Clone(records), nil
}

// How long a record that the log did not take waits before it is tried again.
const (
	retryMin = 100 * time.Millisecond
	retryMax = 10 * time.Second
)

// Run moves the records from Pub/Sub to the log until ctx ends.
func (c *Client) Run(ctx context.Context, g *recordlog.Ingester, log *slog.Logger) {
	s := c.c.Subscriber(c.subscriptionName(c.records()))
	s.ReceiveSettings.MaxOutstandingBytes = 128 << 20
	for ctx.Err() == nil {
		err := s.Receive(ctx, func(ctx context.Context, m *pubsub.Message) {
			// The messages of one author come one after another: the next once this one is answered. One that is given
			// back would let those that have come already overtake it, so it is kept until it is in the log.
			for wait := retryMin; ; wait = min(2*wait, retryMax) {
				err := g.Ingest(ctx, []recordlog.Arrival{{Data: m.Data, Sent: m.PublishTime}})
				if err == nil {
					m.Ack()
					return
				}
				if ctx.Err() == nil {
					log.WarnContext(ctx, "a record waits in the inlet", "error", err, "for", wait.String())
				}
				select {
				case <-ctx.Done():
					m.Nack() // and so do the author's next: the process stops
					return
				case <-time.After(wait):
				}
			}
		})
		if err != nil && ctx.Err() == nil {
			log.ErrorContext(ctx, "receiving from the inlet", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
}

// Pushed is a message that Pub/Sub brought by a request.
type Pushed struct {
	Message struct {
		Data        []byte            `json:"data"`
		Attributes  map[string]string `json:"attributes"`
		PublishTime time.Time         `json:"publishTime"`
	} `json:"message"`
	Subscription string `json:"subscription"`
}

// ParsePushed reads the body of a request of Pub/Sub.
func ParsePushed(body []byte) (Pushed, error) {
	var p Pushed
	err := json.Unmarshal(body, &p)
	if err == nil && p.Subscription == "" {
		err = errors.New("no subscription")
	}
	return p, err
}
