// SPDX-License-Identifier: AGPL-3.0-only

package wake

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// postgresChannel is the channel of the notifications. It is the database's own, so relays do not mix.
const postgresChannel = "relay_wake"

// Postgres carries wake-ups with LISTEN and NOTIFY (ADR-0002 §7). Every process that listens gets each, so a
// wake-up for one wakes one in every process. A process that listens holds one connection beside the pool.
type Postgres struct{ Pool *pgxpool.Pool }

var _ Transport = Postgres{}

// Publish implements Transport.
func (p Postgres) Publish(ctx context.Context, m Message) error {
	_, err := p.Pool.Exec(ctx, "SELECT pg_notify($1, $2)", postgresChannel, m.String())
	return err
}

// Listen implements Transport.
func (p Postgres) Listen(ctx context.Context, want []Message, ready func(), got func(Message)) error {
	pooled, err := p.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection does not go back to the pool: it would go on listening.
	conn := pooled.Hijack()
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "LISTEN "+postgresChannel); err != nil {
		return err
	}
	ready()
	wanted := map[Message]bool{}
	for _, m := range want {
		wanted[m] = true
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if m, ok := ParseMessage(n.Payload); ok && wanted[m] {
			got(m)
		}
	}
}
