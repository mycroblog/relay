// SPDX-License-Identifier: AGPL-3.0-only

// Package recordlog holds the port of the log (ADR-0002): the records that the intake took, in partitions, each
// in the order that the log gave them positions.
package recordlog

import (
	"context"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Log is the log of records. It keeps the promises of ADR-0002 §1:
//
//  1. A record that Append returned survives the loss of any one process, host or broker.
//  2. In a partition, positions only increase: once a position is read, no record appears before it.
//  3. What is held can be read again from any position.
//  4. A partition can be trimmed up to a position.
type Log interface {
	// Append adds the records durably, and returns them with their positions. Received may be zero until the records
	// are read, when the broker does not tell the time it took them.
	// The records of one partition get increasing positions in the order given.
	Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error)
	// Read returns up to limit records of the partition after the position, in order and from the first that is held.
	// It may return fewer than there are, but none only when there is none.
	Read(ctx context.Context, partition int, after int64, limit int) ([]kernel.Record, error)
	// Tail returns the last position given in the partition; 0 when none was.
	Tail(ctx context.Context, partition int) (int64, error)
	// Tails returns the last position given in every partition that has had a record.
	Tails(ctx context.Context) (map[int]int64, error)
	// Before returns the last position of the partition before the first record the log took at or after the
	// time, by the log's clock: the last position given when there is none.
	Before(ctx context.Context, partition int, at time.Time) (int64, error)
	// Expired returns a position up to which every record held in the partition was taken longer ago than age, by
	// the log's clock, and after which the first held was not; 0 when the partition has nothing (ADR-0002 §8).
	Expired(ctx context.Context, partition int, age time.Duration) (int64, error)
	// Trim removes the records of the partition up to the position, and returns how many it removed.
	Trim(ctx context.Context, partition int, through int64) (int, error)
	// Size returns the total size of the records held, as kernel.Record.Size counts it.
	Size(ctx context.Context) (int64, error)
}

// Movable is a log that can take over the records of another, with their positions (ADR-0002 §9).
type Movable interface {
	Log
	// Reset empties the partition, and makes the position after last the next.
	Reset(ctx context.Context, partition int, last int64) error
	// Restore appends records that were in another log, and keeps the time they were received.
	Restore(ctx context.Context, records []kernel.Record) ([]kernel.Record, error)
}
