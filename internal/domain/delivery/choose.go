// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Form is how a record goes to a receiver (ADR-0007 §1).
type Form string

// The forms.
const (
	Skip           Form = ""                // not sent
	AsOriginal     Form = "original"        // the bytes as they arrived
	AnnouncePost   Form = "announce"        // the relay's Announce of the post
	AnnounceCreate Form = "announce-create" // the relay's Announce of the post's Create
)

// EditDelay is how long after it was taken an edit of a post, or a change of its author, from a sender that caches
// these goes to a receiver that fetches them again: longer than Mastodon's cache of three minutes (ADR-0007 §3.7).
const EditDelay = 4 * time.Minute

// Receiver is a participant as the choice of a form sees it.
type Receiver struct {
	Host string
	Caps Capabilities
}

// Choice is the form of a record for a receiver, and whether it waits until EditDelay after it was taken.
type Choice struct {
	Form    Form
	Delayed bool
}

// Choose picks the form of a record for a receiver (ADR-0007 §3): the first rule that applies.
func Choose(r kernel.Record, to Receiver, sender Capabilities) Choice {
	if r.Sender == to.Host { // 1
		return Choice{}
	}
	signed := r.Signatures.LD == kernel.Valid || to.Caps.Proof && r.Signatures.Proof == kernel.Valid
	switch r.Kind {
	case kernel.Create: // 2
		return Choice{Form: newPost(to.Caps.Create, signed, false)}
	case kernel.ServerBoost: // 3: no one follows the server actor, so its Announce as it arrived is dropped
		return Choice{Form: newPost(Drops, false, r.Relayed)}
	case kernel.Boost: // 3
		return Choice{Form: newPost(to.Caps.Boost, signed, r.Relayed)}
	case kernel.Update: // 4
		switch {
		case to.Caps.Create == IfSigned && signed:
			return Choice{Form: AsOriginal}
		case !signed && to.Caps.CreateAnnounceEdits && r.Create != "" && sender.ServesCreate:
			return Choice{Form: AnnounceCreate}
		case to.Caps.RejectsForwarded: // 6
			return Choice{}
		}
		// 7: the receiver fetches the post again, and the sender may serve it from its cache for a while.
		return Choice{Form: AsOriginal, Delayed: to.Caps.RefetchesEdits && sender.CachesPosts}
	}
	// 5, 6: deletes, the author's updates, deletes and moves, pins, likes and what undoes them.
	if to.Caps.RejectsForwarded {
		return Choice{}
	}
	return Choice{Form: AsOriginal, Delayed: r.Kind == kernel.ActorUpdate && to.Caps.RefetchesActors && sender.CachesPosts} // 7
}

// newPost picks the form of a post that is new to the receiver: the original when it takes it, or the
// relay's Announce of the post, unless the post was relayed before.
func newPost(o Original, signed, relayed bool) Form {
	if o == Takes || o == IfSigned && signed {
		return AsOriginal
	}
	if relayed {
		return Skip
	}
	return AnnouncePost
}
