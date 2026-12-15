// SPDX-License-Identifier: AGPL-3.0-only

package wake

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
)

// NATS carries wake-ups as core NATS messages on subjects that start with Prefix. A queue group gives a wake-up to
// one process.
type NATS struct {
	Conn   *nats.Conn
	Prefix string
}

var _ Transport = NATS{}

func (n NATS) subject(m Message) string { return n.Prefix + "." + m.String() }

// Publish implements Transport.
func (n NATS) Publish(_ context.Context, m Message) error { return n.Conn.Publish(n.subject(m), nil) }

// Listen implements Transport. The connection comes back by itself, and its subscriptions with it: ready tells each
// time.
func (n NATS) Listen(ctx context.Context, want []Message, ready func(), got func(Message)) error {
	status := n.Conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
	defer n.Conn.RemoveStatusListener(status)
	for _, m := range want {
		take := func(*nats.Msg) { got(m) }
		var sub *nats.Subscription
		var err error
		if m.All {
			sub, err = n.Conn.Subscribe(n.subject(m), take)
		} else {
			sub, err = n.Conn.QueueSubscribe(n.subject(m), n.Prefix, take)
		}
		if err != nil {
			return err
		}
		defer func() { _ = sub.Unsubscribe() }()
	}
	if err := n.Conn.FlushTimeout(publishTimeout); err != nil {
		return err
	}
	ready()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case s := <-status:
			if s == nats.CLOSED {
				return errors.New("the connection to NATS is closed")
			}
			ready()
		}
	}
}
