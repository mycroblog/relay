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
