// SPDX-License-Identifier: AGPL-3.0-only

// Package delivery sends the records of the log to the participants (ADR-0004): by groups, under leases, in the
// form each takes (ADR-0007).
package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// ErrLost tells that a lease is no longer the caller's: it ran out, and another may have taken it. Nothing of the
// call was kept.
var ErrLost = errors.New("the lease was lost")

// ErrWidth tells that a width of the leases is not one to use.
var ErrWidth = errors.New("the width of the leases must be from 1 to the number of partitions")

// DefaultWidth is how many partitions a lease covers until the operator says otherwise.
const DefaultWidth = 8

// SingleWidth is the same for a database that one process uses: every lease costs writes, and there is nobody to share
// them with.
const SingleWidth = kernel.Partitions

// Ref names a record in the log.
type Ref struct {
	Partition int
	Position  int64
}

// Lease is the right to deliver a range of partitions to a group (ADR-0004 §2).
type Lease struct {
	Group, Range, Width int
	Generation          int64
	// Until is when the lease ends, by the process's clock: the store gives the time before its call plus what the
	// database said remained, so that clocks that differ do not matter (behavior.md §5.4).
	Until time.Time
}

// Partitions returns the partitions of the lease.
func (l Lease) Partitions() []int { return delivery.PartitionsOf(l.Range, l.Width) }

// State is what the delivery of a lease starts from.
type State struct {
	// Positions are the group's, by partition: the last record read. A partition never read is at 0.
	Positions map[int]int64
	// Detached are the participants of the group that are out of it in some of the lease's partitions, by host.
	Detached map[string]Detached
	// Health is of the participants that are not well or have a record that failed, by host.
	Health map[string]Health
	// Refusals are the new posts refused in a row, by host, of the participants that refused the last ones.
	Refusals map[string]int
	// Joined are where the members joined their groups in the lease's partitions: by host and partition, the start
	// of the delivery that the join was for.
	Joined map[string]map[int]time.Time
}

// Detached is a participant out of its group (ADR-0004 §4), in the lease's partitions.
type Detached struct {
	Positions  map[int]int64    // by partition: the last record done
	Exceptions map[Ref]struct{} // records after a position that are done already (ADR-0004 §5)
}

// Health is how a participant fares, shared by every partition (ADR-0004 §4).
type Health struct {
	// Failures in a row; 0 when it is well.
	Failures int
	// NextTry is when it may be tried again, by the process's clock.
	NextTry time.Time
	Reason  string
	// Failing are the records that it failed on and has not got since (ADR-0004 §5).
	Failing map[Ref]Fail
}

// Fail is how a record fails at a participant: how many times it did, and whether the participant was well again
// since the first, so that other records went through.
type Fail struct {
	Tries         int
	OthersThrough bool
	// NextTry is when to try it again, by the process's clock, when others went through as it failed.
	NextTry time.Time
}

// Tries is how often the record that failed the most did.
func (h Health) Tries() int {
	n := 0
	for _, f := range h.Failing {
		n = max(n, f.Tries)
	}
	return n
}

// Unwell is a failure that says the participant is not well.
type Unwell struct {
	Reason     string
	Status     int // of the answer; 0 when there was none
	RetryAfter time.Duration
	// Records are the records that failed; none when it does not count against them.
	Records []Ref
}

// GivenUp is a delivery given up (ADR-0004 §5).
type GivenUp struct {
	Host   string
	Reason Reason
	Count  int64
	// Record, Activity and Response tell which one and why; empty for records that ran out of the log.
	Record, Activity, Response string
}

// Reason is why a delivery was given up.
type Reason string

// The reasons.
const (
	Refused Reason = "refused" // the participant refused the record for good
	Stuck   Reason = "stuck"   // the record kept failing while others went through
	Expired Reason = "expired" // the record left the log before it was sent (ADR-0002 §8)
)

// Reservation is a record to send to one participant at a time (ADR-0004 §7).
type Reservation struct {
	Host   string
	Record Ref
	Form   delivery.Form
	// At is when to send it: the time the record was taken, by the log's clock, and the wait (ADR-0004 §7).
	At time.Time
	// Token names the holder of a claimed reservation.
	Token string
}

// Tally is how the new posts sent to a participant went, in order: whether one was taken, and how many were refused
// after the last that was. It decides when the delivery to it is paused (ADR-0004 §5).
type Tally struct {
	Taken   bool
	Refused int
}

// Progress is what a part of a lease's delivery did. Commit keeps it in one transaction.
type Progress struct {
	// Joined are members that joined in partitions, by host: what was kept of an earlier membership there goes
	// first, before the rest of the progress.
	Joined map[string]Join
	// Positions are the group's new positions.
	Positions map[int]int64
	// Detached are the new positions of participants out of the group, by host and partition: a new row puts a
	// participant out. Exceptions add to its exceptions; those up to its position are dropped.
	Detached map[string]map[int]int64
	// Fallen put participants out where they fell behind, by host and partition: where one is out already, the
	// lower position stays. Two groups may put a participant out at once while it moves between them.
	Fallen     map[string]map[int]int64
	Exceptions map[string][]Ref
	// Rejoined are the participants back in the group in the given partitions.
	Rejoined     map[string][]int
	Reservations []Reservation
	GivenUp      []GivenUp
	Tallies      map[string]Tally
	Unwell       map[string]Unwell
	// Failed are the records that failed as if the participant was not well, while others went through, by host.
	Failed map[string][]Ref
}

// Join is a member that joined its group in some partitions, for the delivery that started then.
type Join struct {
	Since      time.Time
	Partitions []int
	// Keep tells that it came from another group: where it is out, it stays out from where it was.
	Keep bool
}

// Empty reports whether there is nothing to keep.
func (p *Progress) Empty() bool {
	return len(p.Joined) == 0 && len(p.Positions) == 0 && len(p.Detached) == 0 && len(p.Fallen) == 0 && len(p.Exceptions) == 0 && len(p.Rejoined) == 0 &&
		len(p.Reservations) == 0 && len(p.GivenUp) == 0 && len(p.Tallies) == 0 && len(p.Unwell) == 0 && len(p.Failed) == 0
}

// Overview is what the workers look at to find a lease with something to do (ADR-0004 §6).
type Overview struct {
	Width int
	// Positions are every group's, by group and partition; one not there is at 0.
	Positions map[[2]int]int64
	// Detached are the positions of participants out of their groups, by host and partition.
	Detached map[string]map[int]int64
	// Health is of the participants that are not well or have a record that failed.
	Health map[string]Health
	// Leased are the leases that have not run out, by group and range of the width in force.
	Leased map[[2]int]bool
	// Known are the participants that the delivery keeps something of.
	Known []string
}

// Report is how the delivery to a participant went of late and what was given up of it, for the operator (ADR-0004
// §5, behavior.md §8).
type Report struct {
	Counts map[Reason]int64
	Recent []Recent
	// Taken is when it last took a record, to the minute, and Failed when it was last not well, with why; zero
	// for never. Both are by the database's clock.
	Taken, Failed time.Time
	Failure       string
}

// Recent is a delivery given up of late.
type Recent struct {
	Reason                     Reason
	Record, Activity, Response string
	At                         time.Time
}

// Module is the module's name in the record of changes.
const Module = "delivery"

// RecentKept is how many of the deliveries given up of late are kept per participant.
const RecentKept = 20

// Store keeps the state of the delivery.
type Store interface {
	// Width returns the width of the leases in force, and SetWidth changes it: no lease of the new width is given
	// until those of the old one have ended (ADR-0004 §2).
	Width(ctx context.Context) (int, error)
	SetWidth(ctx context.Context, width int) error
	// Changes returns a page of the changes recorded, newest first: SetWidth records one, in its transaction, when
	// someone asked for it under the context (ADR-0009 §6).
	Changes(ctx context.Context, q kernel.Changes) ([]kernel.Change, error)

	// Acquire takes the lease of a group and range of the width in force for hold, unless another holds it or a
	// lease of another width has not ended.
	Acquire(ctx context.Context, group, rng int, hold time.Duration) (Lease, bool, error)
	// Load reads what the lease's delivery starts from.
	Load(ctx context.Context, l Lease) (State, error)
	// Commit keeps the progress and extends the lease for hold, if the lease is still the caller's (ErrLost
	// otherwise). It returns the number of new posts each participant of the tallies has refused in a row.
	Commit(ctx context.Context, l Lease, p Progress, hold time.Duration) (Lease, map[string]int, error)
	// Release ends a lease.
	Release(ctx context.Context, l Lease) error

	Overview(ctx context.Context) (Overview, error)

	// Unwell records that a participant failed: it is tried again after the backoff (ADR-0004 §4).
	Unwell(ctx context.Context, host string, u Unwell) (Health, error)
	// Probe claims the try of a participant that is not well and whose time has come, for hold: one process tries.
	Probe(ctx context.Context, host string, hold time.Duration) (bool, error)
	// Recovered records that a participant took a record again.
	Recovered(ctx context.Context, host string) error

	// Took records that the participants took a record, for the operator. It is not part of the delivery: Recovered
	// and the tallies are.
	Took(ctx context.Context, hosts []string) error

	// Due claims the reservations whose time has come, for hold, but those of participants that are not well
	// before their next try.
	Due(ctx context.Context, limit int, hold time.Duration) ([]Reservation, error)
	// Finish removes a reservation that was sent, or given up when g is not nil.
	Finish(ctx context.Context, r Reservation, g *GivenUp) error
	// Postpone puts a reservation off for d.
	Postpone(ctx context.Context, r Reservation, d time.Duration) error

	// Floors returns, per partition, the last position that each of the groups, every participant out of its
	// group and every reservation has done with: the log may be trimmed up to it (ADR-0002 §8). A group that has
	// never moved in a partition is at 0 there.
	Floors(ctx context.Context, groups int) (map[int]int64, error)
	// Forget removes everything kept of a participant that left.
	Forget(ctx context.Context, host string) error
	// Report tells how the delivery to a participant went of late, and what was given up of it.
	Report(ctx context.Context, host string) (Report, error)
}
