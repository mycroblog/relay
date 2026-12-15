// SPDX-License-Identifier: AGPL-3.0-only

package wake

import (
	"context"

	"github.com/valkey-io/valkey-go"
)

// Valkey carries wake-ups with PUBLISH and SUBSCRIBE. Every process that listens gets each, so a wake-up for one
// wakes one in every process.
type Valkey struct {
	Client valkey.Client
	Prefix string
}

var _ Transport = Valkey{}

// Publish implements Transport.
func (v Valkey) Publish(ctx context.Context, m Message) error {
	return v.Client.Do(ctx, v.Client.B().Publish().Channel(v.Prefix+"."+m.String()).Message("").Build()).Error()
}

// Listen implements Transport.
func (v Valkey) Listen(ctx context.Context, want []Message, ready func(), got func(Message)) error {
	channels := make([]string, len(want))
	by := map[string]Message{}
	for i, m := range want {
		channels[i] = v.Prefix + "." + m.String()
		by[channels[i]] = m
	}
	conn, cancel := v.Client.Dedicate()
	defer cancel()
	lost := conn.SetPubSubHooks(valkey.PubSubHooks{OnMessage: func(msg valkey.PubSubMessage) {
		if m, ok := by[msg.Channel]; ok {
			got(m)
		}
	}})
	if err := conn.Do(ctx, conn.B().Subscribe().Channel(channels...).Build()).Error(); err != nil {
		return err
	}
	ready()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-lost:
		return err
	}
}
