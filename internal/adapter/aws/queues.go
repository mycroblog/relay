// SPDX-License-Identifier: AGPL-3.0-only

// Package aws holds the adapters of Amazon SQS and SNS: the inlet of the log (ADR-0002 §6) and the wake-ups
// (ADR-0002 §7). The shared queues and the topic come from Apply, not from the relay that serves (ADR-0002 §10).
package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/mycroblog/relay/internal/app/recordlog"
)

// Load reads the region and the credentials as the AWS SDK does: from the environment, the shared files, or the
// role of the task. AWS_ENDPOINT_URL names another endpoint.
func Load(ctx context.Context) (aws.Config, error) { return config.LoadDefaultConfig(ctx) }

// Options tell what the relay uses of SQS and SNS.
type Options struct {
	Prefix string // starts the names of the queues and the topic
	Inlet  bool
	Wake   bool
}

// Client is the relay's use of SQS and SNS.
type Client struct {
	Options
	sqs *sqs.Client
	sns *sns.Client
}

// New returns a client with the configuration.
func New(cfg aws.Config, o Options) *Client {
	return &Client{Options: o, sqs: sqs.NewFromConfig(cfg), sns: sns.NewFromConfig(cfg)}
}

func (c *Client) records() string { return c.Prefix + "-records.fifo" }
func (c *Client) wake() string    { return c.Prefix + "-wake" }
func (c *Client) tell() string    { return c.Prefix + "-tell" }

const (
	// hold is how long a message that was received is not given to another.
	hold = 60 * time.Second
	// wakeRetention is the shortest that SQS has: an old wake-up has no use.
	wakeRetention = time.Minute
	// longPoll is how long a receive waits for a message.
	longPoll = 20 * time.Second
	// maxMessage is the most that a message, and a batch of them, may have.
	maxMessage = 1 << 20
)

func seconds(d time.Duration) string { return strconv.Itoa(int(d / time.Second)) }

const (
	attrFIFO       = string(types.QueueAttributeNameFifoQueue)
	attrDedup      = string(types.QueueAttributeNameDeduplicationScope)
	attrThroughput = string(types.QueueAttributeNameFifoThroughputLimit)
	attrRetention  = string(types.QueueAttributeNameMessageRetentionPeriod)
	attrHold       = string(types.QueueAttributeNameVisibilityTimeout)
	attrMax        = string(types.QueueAttributeNameMaximumMessageSize)
	attrPoll       = string(types.QueueAttributeNameReceiveMessageWaitTimeSeconds)
	attrARN        = string(types.QueueAttributeNameQueueArn)
	attrPolicy     = string(types.QueueAttributeNamePolicy)
	attrRedrive    = string(types.QueueAttributeNameRedrivePolicy)
)

// wanted returns the queues that the options need, with their attributes.
func (c *Client) wanted() map[string]map[string]string {
	out := map[string]map[string]string{}
	if c.Inlet {
		out[c.records()] = map[string]string{
			attrFIFO: "true", attrDedup: "messageGroup", attrThroughput: "perMessageGroupId",
			attrRetention: seconds(recordlog.InletRetention), attrHold: seconds(hold), attrMax: strconv.Itoa(maxMessage), attrPoll: seconds(longPoll),
		}
	}
	if c.Wake {
		out[c.wake()] = map[string]string{attrRetention: seconds(wakeRetention), attrHold: "10", attrPoll: seconds(longPoll)}
	}
	return out
}

// Apply makes the queues and the topic that are missing, and brings the others to the configuration.
func (c *Client) Apply(ctx context.Context) error {
	for name, attrs := range c.wanted() {
		_, err := c.url(ctx, name)
		var missing *types.QueueDoesNotExist
		if errors.As(err, &missing) {
			if _, err := c.sqs.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name), Attributes: attrs}); err != nil {
				return fmt.Errorf("queue %s: %w", name, err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("queue %s: %w", name, err)
		}
		has, u, err := c.attributes(ctx, name)
		if err != nil {
			return err
		}
		change := map[string]string{}
		for k, v := range attrs {
			if k != attrFIFO && has[k] != v {
				change[k] = v
			}
		}
		if len(change) > 0 {
			if _, err := c.sqs.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{QueueUrl: aws.String(u), Attributes: change}); err != nil {
				return fmt.Errorf("queue %s: %w", name, err)
			}
		}
	}
	if c.Wake {
		if _, err := c.sns.CreateTopic(ctx, &sns.CreateTopicInput{Name: aws.String(c.tell())}); err != nil {
			return fmt.Errorf("topic %s: %w", c.tell(), err)
		}
	}
	return c.Check(ctx)
}

// Check finds what is missing or does not do what the relay needs.
func (c *Client) Check(ctx context.Context) error {
	for name, attrs := range c.wanted() {
		has, _, err := c.attributes(ctx, name)
		if err != nil {
			return err
		}
		for k, v := range attrs {
			if has[k] != v {
				return fmt.Errorf("queue %s: %s is %q, not %q", name, k, has[k], v)
			}
		}
		if has[attrRedrive] != "" {
			return fmt.Errorf("queue %s: it moves messages to another queue, where the relay does not read them", name)
		}
	}
	if c.Wake {
		arn, err := c.topic(ctx)
		if err != nil {
			return err
		}
		if _, err := c.sns.GetTopicAttributes(ctx, &sns.GetTopicAttributesInput{TopicArn: aws.String(arn)}); err != nil {
			return fmt.Errorf("topic %s: %w", c.tell(), err)
		}
	}
	return nil
}

func (c *Client) url(ctx context.Context, name string) (string, error) {
	out, err := c.sqs.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(name)})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.QueueUrl), nil
}

func (c *Client) attributes(ctx context.Context, name string) (map[string]string, string, error) {
	u, err := c.url(ctx, name)
	if err != nil {
		return nil, "", fmt.Errorf("queue %s: %w", name, err)
	}
	out, err := c.sqs.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: aws.String(u), AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameAll}})
	if err != nil {
		return nil, "", fmt.Errorf("queue %s: %w", name, err)
	}
	return maps.Clone(out.Attributes), u, nil
}

// topic returns the ARN of the topic: it is in the account and the region of the queue of the wake-ups.
func (c *Client) topic(ctx context.Context) (string, error) {
	has, _, err := c.attributes(ctx, c.wake())
	if err != nil {
		return "", err
	}
	parts := strings.Split(has[attrARN], ":") // arn:aws:sqs:region:account:name
	if len(parts) != 6 {
		return "", fmt.Errorf("queue %s: its ARN is %q", c.wake(), has[attrARN])
	}
	parts[2], parts[5] = "sns", c.tell()
	return strings.Join(parts, ":"), nil
}

// allow is the policy that lets the topic send to the queue.
func allow(topic, queue string) (string, error) {
	b, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{
		"Effect": "Allow", "Principal": map[string]string{"Service": "sns.amazonaws.com"}, "Action": "sqs:SendMessage", "Resource": queue,
		"Condition": map[string]any{"ArnEquals": map[string]string{"aws:SourceArn": topic}},
	}}})
	return string(b), err
}
