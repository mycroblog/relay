// SPDX-License-Identifier: AGPL-3.0-only

package aws

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/mycroblog/relay/internal/adapter/wake"
)

// Transport carries wake-ups. One queue that the processes share gives a wake-up to one of them; for what is told to
// all, SNS sends to a queue of each process that listens. A process removes its queue when it stops, and the queues
// of those that died when it starts.
type Transport struct{ c *Client }

var _ wake.Transport = Transport{}

// NewTransport returns the transport of the wake-ups.
func (c *Client) NewTransport() Transport { return Transport{c} }

// The tags of a process's queue: when the process last told that it lives, and its subscription to the topic.
const (
	tagAlive        = "relay-alive"
	tagSubscription = "relay-subscription"
	aliveEvery      = 15 * time.Minute
	aliveAge        = time.Hour
)

// Publish implements wake.Transport.
func (t Transport) Publish(ctx context.Context, m wake.Message) error {
	if m.All {
		arn, err := t.c.topic(ctx)
		if err != nil {
			return err
		}
		_, err = t.c.sns.Publish(ctx, &sns.PublishInput{TopicArn: aws.String(arn), Message: aws.String(m.String())})
		return err
	}
	u, err := t.c.url(ctx, t.c.wake())
	if err != nil {
		return err
	}
	_, err = t.c.sqs.SendMessage(ctx, &sqs.SendMessageInput{QueueUrl: aws.String(u), MessageBody: aws.String(m.String())})
	return err
}

// Listen implements wake.Transport.
func (t Transport) Listen(ctx context.Context, want []wake.Message, ready func(), got func(wake.Message)) error {
	var urls []string
	one, all := false, false
	for _, m := range want {
		one, all = one || !m.All, all || m.All
	}
	if one {
		u, err := t.c.url(ctx, t.c.wake())
		if err != nil {
			return err
		}
		urls = append(urls, u)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	if all {
		if err := t.sweep(ctx); err != nil {
			return err
		}
		u, sub, err := t.own(ctx)
		if u != "" {
			defer t.disown(ctx, u, sub)
		}
		if err != nil {
			return err
		}
		urls = append(urls, u)
		wg.Go(func() { t.live(ctx, u) })
	}
	errs := make([]error, len(urls))
	for i, u := range urls {
		wg.Go(func() {
			defer cancel() // one that ends ends the other
			errs[i] = t.receive(ctx, u, got)
		})
	}
	ready()
	wg.Wait()
	return errors.Join(errs...)
}

func (t Transport) receive(ctx context.Context, u string, got func(wake.Message)) error {
	for {
		out, err := t.c.sqs.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{QueueUrl: aws.String(u), MaxNumberOfMessages: batch, WaitTimeSeconds: int32(longPoll / time.Second)})
		if err != nil {
			return err
		}
		if len(out.Messages) == 0 {
			continue
		}
		for _, m := range out.Messages {
			if w, ok := wake.ParseMessage(aws.ToString(m.Body)); ok {
				got(w)
			}
		}
		if err := t.c.remove(ctx, u, out.Messages); err != nil {
			return err
		}
	}
}

// own makes the queue of this process and subscribes it to the topic.
func (t Transport) own(ctx context.Context) (u, subscription string, err error) {
	topic, err := t.c.topic(ctx)
	if err != nil {
		return "", "", err
	}
	name := t.c.tell() + "-" + strings.ToLower(rand.Text())
	out, err := t.c.sqs.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: aws.String(name),
		Attributes: map[string]string{attrRetention: seconds(wakeRetention), attrHold: "10", attrPoll: seconds(longPoll)},
		Tags:       map[string]string{tagAlive: strconv.FormatInt(time.Now().Unix(), 10)}})
	if err != nil {
		return "", "", err
	}
	u = aws.ToString(out.QueueUrl)
	has, err := t.c.sqs.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{QueueUrl: aws.String(u), AttributeNames: []types.QueueAttributeName{types.QueueAttributeNameQueueArn}})
	if err != nil {
		return u, "", err
	}
	arn := has.Attributes[attrARN]
	policy, err := allow(topic, arn)
	if err != nil {
		return u, "", err
	}
	if _, err := t.c.sqs.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{QueueUrl: aws.String(u), Attributes: map[string]string{attrPolicy: policy}}); err != nil {
		return u, "", err
	}
	s, err := t.c.sns.Subscribe(ctx, &sns.SubscribeInput{TopicArn: aws.String(topic), Protocol: aws.String("sqs"), Endpoint: aws.String(arn),
		ReturnSubscriptionArn: true, Attributes: map[string]string{"RawMessageDelivery": "true"}})
	if err != nil {
		return u, "", err
	}
	subscription = aws.ToString(s.SubscriptionArn)
	_, err = t.c.sqs.TagQueue(ctx, &sqs.TagQueueInput{QueueUrl: aws.String(u), Tags: map[string]string{tagSubscription: subscription}})
	return u, subscription, err
}

func (t Transport) disown(ctx context.Context, u, subscription string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	// What fails here is left for the sweep of the next process.
	if subscription != "" {
		if _, err := t.c.sns.Unsubscribe(ctx, &sns.UnsubscribeInput{SubscriptionArn: aws.String(subscription)}); err != nil {
			return
		}
	}
	_, _ = t.c.sqs.DeleteQueue(ctx, &sqs.DeleteQueueInput{QueueUrl: aws.String(u)})
}

// live tells that the process lives until ctx ends.
func (t Transport) live(ctx context.Context, u string) {
	tick := time.NewTicker(aliveEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		_, _ = t.c.sqs.TagQueue(ctx, &sqs.TagQueueInput{QueueUrl: aws.String(u), Tags: map[string]string{tagAlive: strconv.FormatInt(time.Now().Unix(), 10)}})
	}
}

// sweep removes the queues of processes that died.
func (t Transport) sweep(ctx context.Context) error {
	pages := sqs.NewListQueuesPaginator(t.c.sqs, &sqs.ListQueuesInput{QueueNamePrefix: aws.String(t.c.tell() + "-"), MaxResults: aws.Int32(1000)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, u := range page.QueueUrls {
			tags, err := t.c.sqs.ListQueueTags(ctx, &sqs.ListQueueTagsInput{QueueUrl: aws.String(u)})
			if err != nil {
				continue // gone meanwhile
			}
			at, err := strconv.ParseInt(tags.Tags[tagAlive], 10, 64)
			if err != nil || time.Since(time.Unix(at, 0)) < aliveAge {
				continue // not of a process of the relay, or of one that lives
			}
			t.disown(ctx, u, tags.Tags[tagSubscription])
		}
	}
	return nil
}
