// SPDX-License-Identifier: AGPL-3.0-only

// Package kernel holds what the modules share: the record that the intake appends to the log and the delivery
// reads from it (project/architecture/behavior.md §1), and the partitions of the log (ADR-0002 §2).
package kernel

import (
	"crypto/sha256"
	"encoding/binary"
	"time"
)

// Kind is what a record does.
type Kind string

// The kinds of records (ADR-0011 §1).
const (
	Create      Kind = "create"       // a new post
	Update      Kind = "update"       // an edit of a post
	Delete      Kind = "delete"       // a post deleted
	Boost       Kind = "boost"        // a user's Announce of a post
	ServerBoost Kind = "server-boost" // a server actor's Announce of a post of its host (Akkoma)
	ActorUpdate Kind = "actor-update" // the author changed
	ActorDelete Kind = "actor-delete" // the author's account deleted
	Move        Kind = "move"         // the author moved
	Pin         Kind = "pin"          // Add to the author's featured collection
	Unpin       Kind = "unpin"        // Remove from it
	Like        Kind = "like"         // a like or a reaction
	Undo        Kind = "undo"         // a boost, like or reaction taken back
)

// Visibility is who the activity was addressed to.
type Visibility string

// The visibilities that are relayed (ADR-0011 §1).
const (
	Public   Visibility = "public"   // as:Public in to
	Unlisted Visibility = "unlisted" // as:Public in cc only
	Unknown  Visibility = ""         // not read from the addressing: a server's Announce, and the kinds without it
)

// Verdict is what the check of one of the author's signatures found (ADR-0005 §4).
type Verdict string

// The verdicts.
const (
	Absent       Verdict = "absent"
	Valid        Verdict = "valid"
	Invalid      Verdict = "invalid"
	Unverifiable Verdict = "unverifiable"
)

// Signatures are the verdicts of the author's signatures in a record.
type Signatures struct {
	LD    Verdict // RsaSignature2017
	Proof Verdict // FEP-8b32
}

// Record is an activity that the relay took (behavior.md §1). The body is the bytes as they arrived (FR-205).
type Record struct {
	ID         string // UUID v7; names the record from intake to delivery (ADR-0013 §4)
	Partition  int
	Position   int64 // given by the log when appended
	Kind       Kind
	Activity   string // the activity's id
	Actor      string // the author
	Object     string // the post, or the activity taken back; the author for the kinds about the author
	Sender     string // the host of the participant that sent it
	Visibility Visibility
	Relayed    bool   // the post of a boost was relayed before (ADR-0011 §2)
	Create     string // the id of the post's Create, for an edit when it was relayed (ADR-0007 §3)
	Signatures Signatures
	Body       []byte
	Received   time.Time // set by the log
}

// Size is what the record counts for in the limit of the log (ADR-0011 §4).
func (r Record) Size() int64 {
	return int64(len(r.Body) + len(r.ID) + len(r.Activity) + len(r.Actor) + len(r.Object) + len(r.Sender) + len(r.Create))
}

// Partitions is the number of partitions of the log. It is fixed (ADR-0002 §2); provisional until phase 9
// (project/plan/implementation.md).
const Partitions = 64

// PartitionOf returns the partition of an author: the records of one author keep their order in it.
func PartitionOf(author string) int {
	h := sha256.Sum256([]byte(author))
	return int(binary.BigEndian.Uint64(h[:8]) % Partitions)
}
