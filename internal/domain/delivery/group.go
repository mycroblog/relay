// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// The numbers of the delivery. Provisional until phase 9 (project/plan/implementation.md).
const (
	// Groups is the number of groups of participants without a condition of their own; as many again hold
	// those with one (ADR-0004 §1).
	Groups = 8
	// Majority is the share of a group that, once done with a batch, lets the rest be detached after Grace.
	Majority = 0.9
	Grace    = 5 * time.Second
	// StuckAfter is how many tries of one record failing as unwell make the delivery try another author's
	// record, to tell a problem of the record from one of the receiver (ADR-0004 §5).
	StuckAfter = 3
	// RefusalsToPause is how many new posts in a row a receiver refuses before the delivery to it is paused
	// and the operator is shown (ADR-0004 §5).
	RefusalsToPause = 50
	// MaxExceptions is how many records sent out of order a receiver may have.
	MaxExceptions = 100
	// MinBackoff and MaxBackoff bound the wait before a receiver that is not well is tried again.
	MinBackoff = 10 * time.Second
	MaxBackoff = time.Hour
	// MaxRetryAfter bounds what a receiver may ask to be left alone for.
	MaxRetryAfter = 24 * time.Hour
)

// GroupOf returns the group of a participant: by its host, among the groups of those with a condition when it
// has one (ADR-0004 §1).
func GroupOf(host string, conditioned bool) int {
	h := sha256.Sum256([]byte(host))
	g := int(binary.BigEndian.Uint64(h[:8]) % Groups)
	if conditioned {
		g += Groups
	}
	return g
}

// AllGroups is the number of groups of both kinds.
const AllGroups = 2 * Groups

// Ranges returns how many ranges of partitions a width makes: a lease is one range and one group (ADR-0004 §2).
func Ranges(width int) int { return (kernel.Partitions + width - 1) / width }

// PartitionsOf returns the partitions of a range.
func PartitionsOf(rng, width int) []int {
	var ps []int
	for p := rng * width; p < min((rng+1)*width, kernel.Partitions); p++ {
		ps = append(ps, p)
	}
	return ps
}

// ValidWidth reports whether a width can be used: at least one partition, at most all of them.
func ValidWidth(width int) bool { return width >= 1 && width <= kernel.Partitions }

// Backoff returns how long to wait before trying a receiver that is not well again: twice as long with each
// failure from MinBackoff up to MaxBackoff, or what the receiver asked for when that is longer.
func Backoff(failures int, retryAfter time.Duration) time.Duration {
	d := MinBackoff
	for i := 1; i < failures && d < MaxBackoff; i++ {
		d *= 2
	}
	d = min(d, MaxBackoff)
	return max(d, min(retryAfter, MaxRetryAfter))
}
