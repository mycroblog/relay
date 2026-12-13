// SPDX-License-Identifier: AGPL-3.0-only

// Package limits is the port of the limits that the processes share (ADR-0013): how often something may happen,
// per key.
package limits

import (
	"context"
	"time"
)

// Rate is how often something may happen: Burst at once, and one more every Every.
type Rate struct {
	Burst int
	Every time.Duration
}

// Limiter takes one from the allowance of a key.
type Limiter interface {
	// Allow reports whether one more is allowed now for the key under the rate, and takes it when it is.
	Allow(ctx context.Context, key string, r Rate) (bool, error)
}

// Slots bound how many of something run at once per key, across the processes (ADR-0004 §3).
type Slots interface {
	// Acquire takes one of the key's n slots, waiting until one is free or ctx ends. release gives it back; a slot
	// whose holder vanished frees itself after hold. An error other than ctx's tells that the slots are not at hand:
	// the caller goes on with a lower limit of its own (ADR-0004 §3).
	Acquire(ctx context.Context, key string, n int, hold time.Duration) (release func(), err error)
}
