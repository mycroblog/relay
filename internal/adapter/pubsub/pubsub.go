// SPDX-License-Identifier: AGPL-3.0-only

// Package pubsub holds the adapters of Google Cloud Pub/Sub: the inlet of the log (ADR-0002 §6) and the wake-ups
// (ADR-0002 §7). The shared topics and subscriptions come from Apply, not from the relay that serves (ADR-0002 §10).
package pubsub

import (
	"context"
	"fmt"
	"os"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/mycroblog/relay/internal/app/recordlog"
)

// Push tells Pub/Sub to call the relay, for where a process has the CPU only while it answers a request
// (ADR-0013 §1).
type Push struct {
	// Records and Wake are the URLs that take the records of the inlet and the wake-ups.
	Records, Wake string
	// ServiceAccount and Audience are what the token of a call tells.
	ServiceAccount, Audience string
}

// Options tell what the relay uses of Pub/Sub.
type Options struct {
	Project string
	Region  string // an order of messages holds within one region (ADR-0002 §6)
	Prefix  string // starts the names of the topics and subscriptions
	Inlet   bool
	Wake    bool
	Push    *Push // nil: the relay pulls
}

// Client is a connection to Pub/Sub.
type Client struct {
	Options
	c *pubsub.Client
}

// New connects to Pub/Sub with the credentials of the environment, or to the emulator of PUBSUB_EMULATOR_HOST.
func New(ctx context.Context, o Options, extra ...option.ClientOption) (*Client, error) {
	if o.Region != "" && os.Getenv("PUBSUB_EMULATOR_HOST") == "" {
		extra = append([]option.ClientOption{option.WithEndpoint(o.Region + "-pubsub.googleapis.com:443")}, extra...)
	}
	c, err := pubsub.NewClient(ctx, o.Project, extra...)
	if err != nil {
		return nil, fmt.Errorf("pubsub: %w", err)
	}
	return &Client{Options: o, c: c}, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.c.Close() }

// The names of the shared resources: a topic and the subscription that the relay takes from have the same.
func (c *Client) records() string { return c.Prefix + "-records" }
func (c *Client) wake() string    { return c.Prefix + "-wake" }
func (c *Client) tell() string    { return c.Prefix + "-tell" }

func (c *Client) topicName(id string) string {
	return "projects/" + c.Project + "/topics/" + id
}

func (c *Client) subscriptionName(id string) string {
	return "projects/" + c.Project + "/subscriptions/" + id
}

// wakeRetention is the shortest that Pub/Sub has: an old wake-up has no use.
const wakeRetention = 10 * time.Minute

// wanted returns the topics and subscriptions that the options need.
func (c *Client) wanted() (topics []string, subs []*pubsubpb.Subscription) {
	sub := func(id string, keep time.Duration, ordered bool, url string) *pubsubpb.Subscription {
		s := &pubsubpb.Subscription{
			Name: c.subscriptionName(id), Topic: c.topicName(id), AckDeadlineSeconds: 60,
			MessageRetentionDuration: durationpb.New(keep), EnableMessageOrdering: ordered,
			ExpirationPolicy: &pubsubpb.ExpirationPolicy{}, // never
			RetryPolicy:      &pubsubpb.RetryPolicy{MinimumBackoff: durationpb.New(time.Second), MaximumBackoff: durationpb.New(time.Minute)},
		}
		if c.Push != nil {
			s.PushConfig = &pubsubpb.PushConfig{PushEndpoint: url, AuthenticationMethod: &pubsubpb.PushConfig_OidcToken_{
				OidcToken: &pubsubpb.PushConfig_OidcToken{ServiceAccountEmail: c.Push.ServiceAccount, Audience: c.Push.Audience},
			}}
		}
		return s
	}
	var push Push
	if c.Push != nil {
		push = *c.Push
	}
	if c.Inlet {
		topics = append(topics, c.records())
		subs = append(subs, sub(c.records(), recordlog.InletRetention, true, push.Records))
	}
	if c.Wake {
		topics = append(topics, c.wake(), c.tell())
		w := sub(c.wake(), wakeRetention, false, push.Wake)
		if c.Push != nil {
			w.AckDeadlineSeconds = 600 // the delivery goes on within the request
		}
		subs = append(subs, w)
	}
	return topics, subs
}

// Apply makes the topics and subscriptions that are missing, and brings the others to the configuration.
func (c *Client) Apply(ctx context.Context) error {
	topics, subs := c.wanted()
	for _, id := range topics {
		if _, err := c.c.TopicAdminClient.CreateTopic(ctx, &pubsubpb.Topic{Name: c.topicName(id)}); err != nil && status.Code(err) != codes.AlreadyExists {
			return fmt.Errorf("topic %s: %w", id, err)
		}
	}
	for _, s := range subs {
		_, err := c.c.SubscriptionAdminClient.CreateSubscription(ctx, s)
		if status.Code(err) == codes.AlreadyExists {
			err = c.update(ctx, s)
		}
		if err != nil {
			return fmt.Errorf("subscription %s: %w", s.Name, err)
		}
	}
	return c.Check(ctx)
}

// update brings a subscription that exists to what it should be, where it differs.
func (c *Client) update(ctx context.Context, want *pubsubpb.Subscription) error {
	admin := c.c.SubscriptionAdminClient
	is, err := admin.GetSubscription(ctx, &pubsubpb.GetSubscriptionRequest{Subscription: want.Name})
	if err != nil {
		return err
	}
	var paths []string
	for path, same := range map[string]bool{
		"ack_deadline_seconds":       is.AckDeadlineSeconds == want.AckDeadlineSeconds,
		"message_retention_duration": is.MessageRetentionDuration.AsDuration() == want.MessageRetentionDuration.AsDuration(),
		"expiration_policy":          is.ExpirationPolicy != nil && is.ExpirationPolicy.Ttl == nil,
		"retry_policy":               proto.Equal(is.RetryPolicy, want.RetryPolicy),
		"push_config": is.GetPushConfig().GetPushEndpoint() == want.GetPushConfig().GetPushEndpoint() &&
			proto.Equal(is.GetPushConfig().GetOidcToken(), want.GetPushConfig().GetOidcToken()),
	} {
		if !same {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	_, err = admin.UpdateSubscription(ctx, &pubsubpb.UpdateSubscriptionRequest{Subscription: want, UpdateMask: &fieldmaskpb.FieldMask{Paths: paths}})
	return err
}

// Check finds what is missing or does not do what the relay needs.
func (c *Client) Check(ctx context.Context) error {
	topics, subs := c.wanted()
	for _, id := range topics {
		if _, err := c.c.TopicAdminClient.GetTopic(ctx, &pubsubpb.GetTopicRequest{Topic: c.topicName(id)}); err != nil {
			return fmt.Errorf("topic %s: %w", id, err)
		}
	}
	for _, want := range subs {
		s, err := c.c.SubscriptionAdminClient.GetSubscription(ctx, &pubsubpb.GetSubscriptionRequest{Subscription: want.Name})
		if err != nil {
			return fmt.Errorf("subscription %s: %w", want.Name, err)
		}
		switch {
		case s.Topic != want.Topic:
			return fmt.Errorf("subscription %s: it is of %s", s.Name, s.Topic)
		case s.EnableMessageOrdering != want.EnableMessageOrdering:
			return fmt.Errorf("subscription %s: its ordering of messages cannot be changed; remove it and apply again", s.Name)
		case s.MessageRetentionDuration.AsDuration() < want.MessageRetentionDuration.AsDuration():
			return fmt.Errorf("subscription %s: it keeps messages for %s only", s.Name, s.MessageRetentionDuration.AsDuration())
		case s.Filter != "":
			return fmt.Errorf("subscription %s: it has a filter", s.Name)
		case s.GetPushConfig().GetPushEndpoint() != want.GetPushConfig().GetPushEndpoint():
			return fmt.Errorf("subscription %s: it pushes to %q, not %q", s.Name, s.GetPushConfig().GetPushEndpoint(), want.GetPushConfig().GetPushEndpoint())
		case want.PushConfig != nil && !proto.Equal(s.GetPushConfig().GetOidcToken(), want.GetPushConfig().GetOidcToken()):
			return fmt.Errorf("subscription %s: the service account or the audience of its calls is another", s.Name)
		}
	}
	return nil
}
