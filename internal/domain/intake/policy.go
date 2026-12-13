// SPDX-License-Identifier: AGPL-3.0-only

package intake

import (
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// Known is what the intake remembers of the post and the author of an activity.
type Known struct {
	PostDeleted   bool   // a Delete of the post was taken (ADR-0011 §3)
	AuthorDeleted bool   // a Delete of the author's account was taken
	Relayed       bool   // the post was relayed: its Create or a boost of it was taken (ADR-0011 §2)
	Create        string // the id of the post's Create, when it was taken
}

// Decide applies what the intake remembers and the relay's condition to a decision of Classify, and returns
// why the activity is not relayed, or "". blocked tells whether the post is of a blocked domain (FR-107).
func Decide(d Decision, k Known, relay filter.Condition, blocked bool) Drop {
	switch d.Kind {
	case kernel.Create, kernel.Update:
		if k.PostDeleted || k.AuthorDeleted {
			return Overtaken
		}
	case kernel.ActorUpdate:
		if k.AuthorDeleted {
			return Overtaken
		}
	}
	if blocked {
		return Blocked
	}
	// The condition is applied here only to a new post carried whole; boosts, edits and posts that are only a
	// URI are judged after they are in the log, with their history and what is fetched of them (ADR-0008 §4).
	if d.Kind == kernel.Create && d.Post != nil && !relay.Admits(*d.Post) {
		return Condition
	}
	return ""
}

// MarkKind is what the intake remembers of a URI.
type MarkKind string

// The marks.
const (
	DeletedPost   MarkKind = "deleted-post"
	DeletedAuthor MarkKind = "deleted-author"
	RelayedPost   MarkKind = "relayed-post"
)

// Mark is a URI to remember with what was taken. Value is what a mark keeps of it: the id of the Create of a
// relayed post; empty for the rest.
type Mark struct {
	Kind  MarkKind
	URI   string
	Value string
}

// Marks returns what to remember once the activity of the decision is taken.
func Marks(d Decision) []Mark {
	switch d.Kind {
	case kernel.Delete:
		return []Mark{{Kind: DeletedPost, URI: d.Object}}
	case kernel.ActorDelete:
		return []Mark{{Kind: DeletedAuthor, URI: d.Actor}}
	case kernel.Create:
		return []Mark{{RelayedPost, d.Object, d.Activity}}
	case kernel.Boost, kernel.ServerBoost:
		return []Mark{{Kind: RelayedPost, URI: d.Object}}
	}
	return nil
}

// Subjects are the URIs whose marks Decide reads: the post, and the author.
func Subjects(d Decision) (post, author string) {
	switch d.Kind {
	case kernel.Create, kernel.Update, kernel.Boost, kernel.ServerBoost:
		return d.Object, d.Actor
	}
	return "", d.Actor
}

// Record makes the record of a decision taken from the sender.
func Record(d Decision, known Known, sender string, sig kernel.Signatures, body []byte) kernel.Record {
	r := kernel.Record{
		Partition: kernel.PartitionOf(d.Actor), Kind: d.Kind, Activity: d.Activity, Actor: d.Actor, Object: d.Object,
		Sender: sender, Visibility: d.Visibility, Relayed: known.Relayed && (d.Kind == kernel.Boost || d.Kind == kernel.ServerBoost),
		Signatures: sig, Body: body,
	}
	if d.Kind == kernel.Update {
		r.Create = known.Create
	}
	return r
}
