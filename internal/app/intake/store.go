// SPDX-License-Identifier: AGPL-3.0-only

// Package intake holds the procedures of the intake (ADR-0011): taking an activity from a participant into the
// log once, and what the intake remembers to judge the next ones.
package intake

import (
	"context"
	"time"

	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// Settings are what the operator decides of the intake.
type Settings struct {
	Condition filter.Condition // the relay's condition (FR-231), normalized
	Retention time.Duration    // how long the log holds a record (ADR-0002 §8)
	LogLimit  int64            // the size of the log at which the intake refuses with 503; 0 for none (ADR-0011 §4)
	// AttributeRetention is how long the history of a post's hashtags and languages is kept (ADR-0008 §3).
	AttributeRetention time.Duration
}

// State is what a change of the settings records of them (ADR-0009 §6).
type State struct {
	Condition                 filter.Condition `json:"condition"`
	RetentionSeconds          int64            `json:"retention_seconds"`
	LogLimit                  int64            `json:"log_limit"`
	AttributeRetentionSeconds int64            `json:"attribute_retention_seconds"`
}

// StateOf is the State of the settings.
func StateOf(s Settings) State {
	return State{Condition: s.Condition, RetentionSeconds: int64(s.Retention / time.Second), LogLimit: s.LogLimit,
		AttributeRetentionSeconds: int64(s.AttributeRetention / time.Second)}
}

// Module is the module's name in the record of changes.
const Module = "intake"

// DefaultSettings hold until the operator changes them: no condition, three days of the log, no limit, thirty days
// of the history of posts.
var DefaultSettings = Settings{Retention: 72 * time.Hour, AttributeRetention: 30 * 24 * time.Hour}

// Claimed is what a claim of an activity found.
type Claimed int

// The outcomes of a claim (ADR-0011 §2).
const (
	Mine  Claimed = iota // the caller holds the activity until it settles, releases, or the hold ends
	Taken                // the activity was taken before
	Busy                 // another holds the activity
)

// Store keeps the intake's state.
type Store interface {
	// Settings returns the settings; DefaultSettings when none were put.
	Settings(ctx context.Context) (Settings, error)
	PutSettings(ctx context.Context, s Settings) error
	// Changes returns a page of the changes recorded, newest first: PutSettings records one, in its transaction,
	// when someone asked for it under the context (ADR-0009 §6).
	Changes(ctx context.Context, q kernel.Changes) ([]kernel.Change, error)

	// Claim holds the activity for the token for the hold, unless it was taken or another holds it. An expired
	// hold or record of a taken activity counts as none.
	Claim(ctx context.Context, activity, token string, hold time.Duration) (Claimed, error)
	// Release gives up the token's hold of the activity.
	Release(ctx context.Context, activity, token string) error
	// Settle records the activity as taken for keep, and remembers the marks for keep, in one transaction.
	Settle(ctx context.Context, activity string, keep time.Duration, marks []intake.Mark) error
	// Known returns what is remembered of the post (when not empty) and the author.
	Known(ctx context.Context, post, author string) (intake.Known, error)
	// Sweep removes up to limit expired holds, records and marks, and returns how many it removed.
	Sweep(ctx context.Context, limit int) (int, error)
}
