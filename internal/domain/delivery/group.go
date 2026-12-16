// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"crypto/sha256"
	"encoding/binary"
	"net/http"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// The numbers of the delivery.
const (
	// Groups is the number of groups of participants without a condition of their own; as many again hold
	// those with one (ADR-0004 §1).
	Groups = 8
	// Grace is how much longer than the others a participant may take over a batch before it is put out of the group.
	Grace = 500 * time.Millisecond
	// UnwellAfter is how many records of different authors in a row that fail make a participant not well, when
	// there are as many.
	UnwellAfter = 3
	// StuckAfter is how many tries of one record fail with 500, while others go through, before it is given up: about
	// five minutes by Backoff. A 500 is mostly the record's doing (ADR-0004 §5).
	StuckAfter = 6
	// AwayAfter is the same for the failures that tell of the receiver and not of the record, such as 503 and no
	// answer in time: about twenty minutes. A receiver of which a part is away answers so to some requests by
	// chance, and loses nothing by it.
	AwayAfter = 8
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

// GiveUpAfter returns how many tries of one record may fail while others go through. status is that of the last
// answer, 0 for none.
func GiveUpAfter(status int) int {
	if status == http.StatusInternalServerError {
		return StuckAfter
	}
	return AwayAfter
}

// Late returns how long a participant may keep the relay waiting over a batch when the others took about typical: one
// that takes longer is put out of the group (ADR-0004 §4).
func Late(typical time.Duration) time.Duration { return Grace + 3*typical }

// Alone is the same while none of the others is done: the grace for each of the turns that the requests of the batch
// take at the least, one after another.
func Alone(turns int) time.Duration { return Grace * time.Duration(max(turns, 1)) }
