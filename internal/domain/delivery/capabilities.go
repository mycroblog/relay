// SPDX-License-Identifier: AGPL-3.0-only

// Package delivery holds the decisions of the delivery (ADR-0004, ADR-0007): what each participant takes, in
// which form a record goes to it, what a failure means, and how the participants are put in groups.
package delivery

import "strings"

// Original is whether a receiver takes the author's own activity forwarded by the relay.
type Original int

// The ways a receiver takes an original (ADR-0007 §2).
const (
	Takes    Original = iota // whatever the signatures
	IfSigned                 // when the author's signature that it wants holds
	Drops                    // never: it drops it, or fetches the post anew
)

// Capabilities are what a server takes from a relay, and what it serves as a sender (ADR-0007 §2). The
// differences between implementations are here only (ADR-0001 §8).
type Capabilities struct {
	Create Original // a new post
	Boost  Original // a boost; the post is brought by it
	// Proof tells that a FEP-8b32 proof counts as the author's signature, besides an LD signature.
	Proof bool
	// RejectsForwarded tells that every forwarded activity is refused: no original is sent (ADR-0007 §3.6).
	RejectsForwarded bool
	// CreateAnnounceEdits tells that the Announce of a post's Create brings its edit (ADR-0007 §3.4).
	CreateAnnounceEdits bool
	// RefetchesEdits tells that a forwarded edit is a sign to fetch the post again (ADR-0007 §3.7).
	RefetchesEdits bool
	// RefetchesActors tells the same of a forwarded change of the author.
	RefetchesActors bool

	// As a sender: ServesCreate tells that the URI of a Create can be fetched (GoToSocial answers 404), and
	// CachesPosts that a post or an actor is served from a cache that a change does not clear (Mastodon, three minutes).
	ServesCreate bool
	CachesPosts  bool
}

// The capabilities of the implementations checked by test/interop: Mastodon v4.7.3, Misskey 2026.10.0,
// GoToSocial v0.22.1, Akkoma v3.20.0 and `my`.
var (
	mastodon   = Capabilities{Create: IfSigned, Boost: IfSigned, Proof: true, CreateAnnounceEdits: true, ServesCreate: true, CachesPosts: true}
	misskey    = Capabilities{Create: IfSigned, Boost: IfSigned, ServesCreate: true}
	gotosocial = Capabilities{Create: Takes, Boost: Drops, RefetchesEdits: true}
	akkoma     = Capabilities{Create: Drops, Boost: Drops, RejectsForwarded: true, ServesCreate: true}
	my         = Capabilities{Create: Takes, Boost: Takes, RefetchesEdits: true, RefetchesActors: true, ServesCreate: true}
	// Unknown is for a server whose software is not in the table: it wants an LD signature, and an original
	// that it cannot use does it no harm (ADR-0007 §2, §4).
	Unknown = Capabilities{Create: IfSigned, Boost: IfSigned, ServesCreate: true}
)

// CapabilitiesOf looks up the capabilities of a server by the software its nodeinfo names (ADR-0007 §4). The
// table is by name: the versions checked are above, and a version that behaves otherwise gets its own entry.
// Pleroma and the other forks of Akkoma are unknown until checked.
func CapabilitiesOf(name, version string) Capabilities {
	_ = version
	switch strings.ToLower(name) {
	case "mastodon":
		return mastodon
	case "misskey":
		return misskey
	case "gotosocial":
		return gotosocial
	case "akkoma":
		return akkoma
	case "my":
		return my
	}
	return Unknown
}
