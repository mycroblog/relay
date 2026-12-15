// SPDX-License-Identifier: AGPL-3.0-only

package aws

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

const (
	// batch is the most messages that SQS takes or gives in one request.
	batch = 10
	// receivers is how many receive from the inlet at once in a process. Provisional until phase 9.
	receivers = 8
	// The beginnings of a message: a record itself, or the id of one that is in the database.
	whole, ref = "r:", "i:"
	// room is what a batch leaves for what SQS counts besides the bodies.
	room = 8 << 10
)

// Inlet is the log whose records go through SQS on their way to the database (ADR-0002 §6).
type Inlet struct {
	recordlog.Log // in the database
	c             *Client
	in            recordlog.Inbound
	url           string
}

var _ recordlog.Log = (*Inlet)(nil)

// NewInlet returns the inlet of the log, whose side in the database is in.
func (c *Client) NewInlet(ctx context.Context, l recordlog.Log, in recordlog.Inbound) (*Inlet, error) {
	u, err := c.url(ctx, c.records())
	if err != nil {
		return nil, fmt.Errorf("queue %s: %w", c.records(), err)
	}
	return &Inlet{Log: l, c: c, in: in, url: u}, nil
}

// message is a record as SQS takes it: text.
func message(r kernel.Record) (string, error) {
	b, err := recordlog.Encode(r)
	if err != nil {
		return "", err
	}
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	if _, err := w.Write(b); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return whole + base64.StdEncoding.EncodeToString(z.Bytes()), nil
}

func parse(body string) (recordlog.Arrival, error) {
	if id, ok := strings.CutPrefix(body, ref); ok {
		return recordlog.Arrival{Ref: id}, nil
	}
	s, ok := strings.CutPrefix(body, whole)
	if !ok {
		return recordlog.Arrival{}, errors.New("not a message of the relay")
	}
	z, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return recordlog.Arrival{}, err
	}
	r, err := gzip.NewReader(bytes.NewReader(z))
	if err != nil {
		return recordlog.Arrival{}, err
	}
	b, err := io.ReadAll(io.LimitReader(r, recordlog.MaxEncoded+1))
	if err == nil && len(b) > recordlog.MaxEncoded {
		err = errors.New("larger than a record")
	}
	return recordlog.Arrival{Data: b}, err
}

// Append implements recordlog.Log: the records are in SQS when it returns, and have no position yet.
func (i *Inlet) Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	var entries []types.SendMessageBatchRequestEntry
	size := 0
	flush := func() error {
		if len(entries) == 0 {
			return nil
		}
		out, err := i.c.sqs.SendMessageBatch(ctx, &sqs.SendMessageBatchInput{QueueUrl: aws.String(i.url), Entries: entries})
		if err != nil {
			return fmt.Errorf("sqs: %w", err)
		}
		if len(out.Failed) > 0 {
			f := out.Failed[0]
			return fmt.Errorf("sqs: %d of %d messages were not taken: %s %s", len(out.Failed), len(entries), aws.ToString(f.Code), aws.ToString(f.Message))
		}
		entries, size = nil, 0
		return nil
	}
	for _, r := range records {
		m, err := message(r)
		if err != nil {
			return nil, err
		}
		if len(m) > maxMessage-room {
			b, err := recordlog.Encode(r)
			if err != nil {
				return nil, err
			}
			if err := i.in.Spill(ctx, r.ID, b); err != nil {
				return nil, err
			}
			m = ref + r.ID
		}
		if len(entries) == batch || size+len(m) > maxMessage-room {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		entries = append(entries, types.SendMessageBatchRequestEntry{
			Id: aws.String(strconv.Itoa(len(entries))), MessageBody: aws.String(m),
			MessageGroupId: aws.String(recordlog.OrderOf(r)), MessageDeduplicationId: aws.String(r.ID),
		})
		size += len(m)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return slices.Clone(records), nil
}

// inletPoll is how long a receive from the inlet waits for a record. A process that stops lets it end: SQS may have
// given it records, which nobody else would get before the hold ends.
const inletPoll = 5 * time.Second

// Run moves the records from SQS to the log until ctx ends. One receiver at a time asks for records, so that an idle
// process asks little; the others move what came.
func (c *Client) Run(ctx context.Context, g *recordlog.Ingester, log *slog.Logger) {
	var wg sync.WaitGroup
	turn := make(chan struct{}, 1)
	for range receivers {
		wg.Go(func() {
			u := ""
			for {
				select {
				case <-ctx.Done():
					return
				case turn <- struct{}{}:
				}
				if ctx.Err() != nil {
					<-turn
					return
				}
				var ms []types.Message
				var err error
				if u == "" {
					u, err = c.url(ctx, c.records())
				}
				if err == nil {
					ms, err = c.receive(ctx, u)
				}
				<-turn
				if err == nil && len(ms) > 0 {
					err = c.ingest(ctx, u, ms, g, log)
				}
				if err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "moving records out of the inlet", "error", err)
					select {
					case <-ctx.Done():
					case <-time.After(time.Second):
					}
				}
			}
		})
	}
	wg.Wait()
}

func (c *Client) receive(ctx context.Context, u string) ([]types.Message, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inletPoll+10*time.Second)
	defer cancel()
	out, err := c.sqs.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
		QueueUrl: aws.String(u), MaxNumberOfMessages: batch, WaitTimeSeconds: int32(inletPoll / time.Second),
		MessageSystemAttributeNames: []types.MessageSystemAttributeName{types.MessageSystemAttributeNameSentTimestamp},
	})
	if err != nil {
		return nil, err
	}
	return out.Messages, nil
}

// ingest moves one batch. SQS gives nothing more of an author while a message of them is held: what fails here is
// given again before what comes after it.
func (c *Client) ingest(ctx context.Context, u string, ms []types.Message, g *recordlog.Ingester, log *slog.Logger) error {
	var as []recordlog.Arrival
	for _, m := range ms {
		a, err := parse(aws.ToString(m.Body))
		if err != nil {
			log.ErrorContext(ctx, "the inlet gave what is not a record; it is dropped", "error", err, "message", aws.ToString(m.MessageId))
			continue
		}
		if ms, err := strconv.ParseInt(m.Attributes[string(types.MessageSystemAttributeNameSentTimestamp)], 10, 64); err == nil {
			a.Sent = time.UnixMilli(ms)
		}
		as = append(as, a)
	}
	// Within the hold: after it, another has the messages.
	ictx, cancel := context.WithTimeout(ctx, hold/2)
	defer cancel()
	if err := g.Ingest(ictx, as); err != nil {
		c.giveBack(ctx, u, ms)
		return err
	}
	return c.remove(ctx, u, ms) // when it fails, they are given again, and not appended again
}

func (c *Client) remove(ctx context.Context, u string, ms []types.Message) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	entries := make([]types.DeleteMessageBatchRequestEntry, len(ms))
	for i, m := range ms {
		entries[i] = types.DeleteMessageBatchRequestEntry{Id: aws.String(strconv.Itoa(i)), ReceiptHandle: m.ReceiptHandle}
	}
	out, err := c.sqs.DeleteMessageBatch(ctx, &sqs.DeleteMessageBatchInput{QueueUrl: aws.String(u), Entries: entries})
	if err == nil && len(out.Failed) > 0 {
		err = fmt.Errorf("sqs: %d messages were not removed: %s", len(out.Failed), aws.ToString(out.Failed[0].Message))
	}
	return err
}

// giveBack lets the messages be given again at once, the last first, so that an author's later ones are not free
// before the earlier; SQS gives them in their order whatever happens. When it fails, they are free after the hold.
func (c *Client) giveBack(ctx context.Context, u string, ms []types.Message) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	entries := make([]types.ChangeMessageVisibilityBatchRequestEntry, 0, len(ms))
	for i := len(ms) - 1; i >= 0; i-- {
		entries = append(entries, types.ChangeMessageVisibilityBatchRequestEntry{Id: aws.String(strconv.Itoa(i)), ReceiptHandle: ms[i].ReceiptHandle, VisibilityTimeout: 0})
	}
	_, _ = c.sqs.ChangeMessageVisibilityBatch(ctx, &sqs.ChangeMessageVisibilityBatchInput{QueueUrl: aws.String(u), Entries: entries})
}
