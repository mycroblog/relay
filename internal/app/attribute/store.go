// SPDX-License-Identifier: AGPL-3.0-only

// Package attribute keeps the history of the hashtags and languages of the posts that the relay took, and fills it
// from the log: the conditions on posts read it when they deliver (ADR-0008 §3, §4).
package attribute

import (
	"context"
	"errors"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// Entry is what a record left of a post: its attributes after the record, or that they could not be known.
type Entry struct {
	Object   string
	Record   string    // the record's ID
	Received time.Time // when the record was taken
	Known    bool
	Attrs    filter.Attributes
	Expires  time.Time
}

// Claim is a partition that one filler fills, fenced by its generation.
type Claim struct {
	Partition  int
	Position   int64 // filled through
	Generation int64
}

// ErrLost means that the claim expired and another may have taken the partition.
var ErrLost = errors.New("the claim of the partition was lost")

// Store keeps the history and how far each partition of the log was filled.
type Store interface {
	// Claim takes up to limit of the partitions that no one fills, for hold.
	Claim(ctx context.Context, among []int, limit int, hold time.Duration) ([]Claim, error)
	// Fill keeps the entries and moves the claimed partition on to through, in one transaction, and holds the claim
	// for hold again. It returns ErrLost when the claim is no longer held.
	Fill(ctx context.Context, c Claim, through int64, entries []Entry, hold time.Duration) (Claim, error)
	// Release gives a claim back.
	Release(ctx context.Context, c Claim) error
	// Filled returns how far each partition was filled; a partition that was not is at 0.
	Filled(ctx context.Context) (map[int]int64, error)
	// History returns the unexpired entries of the posts, by post, oldest first.
	History(ctx context.Context, objects []string) (map[string][]Entry, error)
	// Trim removes up to limit expired entries, and returns how many it removed.
	Trim(ctx context.Context, limit int) (int, error)
}
