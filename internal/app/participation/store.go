// SPDX-License-Identifier: AGPL-3.0-only

// Package participation holds the procedures of the participation module (ADR-0006): joining and leaving, the
// operator's decisions, the responses to the servers, the relay's actor, and the software of the participants.
package participation

import (
	"context"
	"errors"
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	"github.com/mycroblog/relay/internal/domain/participation"
)

// Settings are how the relay takes new servers and presents its actor.
type Settings struct {
	JoinMode    participation.JoinMode `json:"join_mode"`
	DisplayName string                 `json:"display_name"` // empty: the host
	Summary     string                 `json:"summary"`
}

// DefaultSettings hold until the operator changes them: joining by approval (ADR-0006 §3).
var DefaultSettings = Settings{JoinMode: participation.ByApproval}

// Change is a decision on a participant: its next state, and the responses to reserve with it. It returns an
// error to change nothing.
type Change func(current *participation.Participant) (participation.Participant, []participation.Response, error)

// Reserved is a response whose turn has come, leased to the caller.
type Reserved struct {
	ID       int64
	Host     string
	Token    string
	Attempts int
	Created  time.Time
	participation.Response
}

// Software is what a participant's nodeinfo says it runs (ADR-0006 §6).
type Software struct{ Name, Version string }

// Record is a participant with what the operator sees of it.
type Record struct {
	participation.Participant
	Software          Software
	LastResponseError string
	CreatedAt         time.Time
	// DeliveringSince is when the delivery to the participant first started, by the database's clock: what was
	// taken before is not sent to it (behavior.md §6). Zero while it never started; kept over a pause.
	DeliveringSince time.Time
	// Condition is the participant's own condition (FR-232), normalized; empty for none.
	Condition filter.Condition
	// Moves are when it got or lost a condition while the delivery went to it, oldest first.
	Moves []Move
}

// Move is when a participant got or lost a condition of its own, and so moved to another group (ADR-0004 §1).
type Move struct {
	At          time.Time // by the database's clock
	Conditioned bool      // whether it has a condition after the move
}

// Block is a blocked domain, with its subdomains (ADR-0006 §3).
type Block struct {
	Domain  string    `json:"domain"`
	Reason  string    `json:"reason"`
	Created time.Time `json:"-"`
}

// State is what a change of a participant records of it before and after (ADR-0009 §6).
type State struct {
	Approval participation.Approval `json:"approval"`
	Delivery participation.Delivery `json:"delivery"`
}

// StateOf is the State of a participant, or nil for none.
func StateOf(p *participation.Participant) *State {
	if p == nil {
		return nil
	}
	return &State{Approval: p.Approval, Delivery: p.Delivery}
}

// Module is the module's name in the record of changes.
const Module = "participation"

// ErrLeaseLost means that another worker took the response: its lease ran out.
var ErrLeaseLost = errors.New("the lease of the response was lost")

// Store keeps the participation module's state.
type Store interface {
	// Settings returns the settings; DefaultSettings when none were put.
	Settings(ctx context.Context) (Settings, error)
	PutSettings(ctx context.Context, s Settings) error

	// Participant returns the participant at the host; found is false when there is none.
	Participant(ctx context.Context, host string) (r Record, found bool, err error)
	// Participants lists the participants, with the approval given or all when it is empty.
	Participants(ctx context.Context, approval participation.Approval) ([]Record, error)
	// Update applies the change to the participant at the host in one transaction, and reserves its responses
	// to be sent after delay (FR-106).
	Update(ctx context.Context, host string, delay time.Duration, change Change) (participation.Participant, error)
	// Followers and Following count the accepted participants and the accepted follow-backs.
	Followers(ctx context.Context) (int64, error)
	Following(ctx context.Context) (int64, error)

	// Claim leases the first response of a server whose turn has come; found is false when none has.
	Claim(ctx context.Context, lease time.Duration) (r Reserved, found bool, err error)
	// Complete removes a sent response and applies the change of its delivery to the participant in one
	// transaction. lastError is kept for the operator; empty when the response was delivered.
	Complete(ctx context.Context, r Reserved, delivered bool, lastError string) error
	// Retry puts the response back to be sent after delay.
	Retry(ctx context.Context, r Reserved, delay time.Duration, lastError string) error

	// SoftwareDue lists the accepted participants whose software was not read within the interval.
	SoftwareDue(ctx context.Context, interval time.Duration, limit int) ([]string, error)
	SetSoftware(ctx context.Context, host string, s Software) error

	// SetCondition puts the participant's own condition, and records a move when it got or lost one while the
	// delivery goes to it, in one transaction. found is false when there is no participant at the host.
	SetCondition(ctx context.Context, host string, c filter.Condition) (found bool, err error)
	// ForgetMoves removes the moves older than age.
	ForgetMoves(ctx context.Context, age time.Duration) error

	// Blocks lists the blocked domains, normalized, and BlockList them with their reasons.
	Blocks(ctx context.Context) ([]string, error)
	BlockList(ctx context.Context) ([]Block, error)
	AddBlock(ctx context.Context, domain, reason string) error
	// RemoveBlock reports whether the domain was blocked.
	RemoveBlock(ctx context.Context, domain string) (bool, error)

	// Changes returns a page of the changes recorded, newest first. Every method that changes something records
	// it, in its transaction, when someone asked for it under the context (kernel.Doing, ADR-0009 §6).
	Changes(ctx context.Context, q kernel.Changes) ([]kernel.Change, error)
}
