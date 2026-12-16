//go:build interop

package interop

import "time"

// The tables of project/adr/0007-receiver-capabilities.md §2, as the tests expect them. A change here is a
// change of the ADR.

// fetches tells whether the receiver can fetch the sender's posts at all. Mastodon refuses actors without an
// inbox, and the actors with which an Akkoma installed since 3.20 signs its fetches have none: the Mastodon in
// secure mode, which wants every fetch signed, answers Akkoma 401.
func fetches(from, to string) bool { return from != "mastodon" || to != "akkoma" }

// takesAnnounce tells whether the receiver takes a post by the relay's Announce. `my` takes no unlisted post
// from a relay.
func takesAnnounce(from, to, visibility string) bool {
	return fetches(from, to) && (to != "my" || visibility == "public")
}

// isMastodon tells the two Mastodons apart from the rest.
func isMastodon(server string) bool { return server == "mastodon" || server == "open" }

// takesOriginal tells whether the receiver takes the author's own activity from the relay. ld is whether the
// author signed it.
func takesOriginal(kind, from, to string, ld bool) bool {
	switch kind {
	case "Create":
		// GoToSocial fetches the post again from its server.
		return to == "my" || to == "gotosocial" || (isMastodon(to) || to == "misskey") && ld
	case "Update":
		// `my` and GoToSocial fetch the post again instead of trusting the Update. Mastodon serves the JSON of a
		// post from a cache for up to three minutes and keeps it over an edit, so right after an edit they get
		// the old text. ADR-0007 §3 forwards them late; TestEditDelayed checks that.
		return isMastodon(to) && ld || to == "gotosocial" && from == "my" || to == "my" && from == "gotosocial"
	case "Delete":
		return to == "my" || (isMastodon(to) || to == "misskey") && ld
	case "Move":
		// `my` fetches the Move from its server, where Mastodon has none.
		return (isMastodon(to) || to == "misskey") && ld
	case "boost is undone":
		// `my` fetches the Undo from its server, and nobody serves one.
		return to == "misskey" && ld
	case "Update of the author":
		// Misskey cannot verify the signature of a Mastodon actor since 4.5: its JSON-LD safe mode refuses the
		// WebFinger context.
		// `my` fetches the author again, and Mastodon serves the old actor for mastodonCache.
		return to == "my" && !isMastodon(from) || isMastodon(to) && ld || to == "misskey" && ld && !isMastodon(from)
	case "boost brings the post":
		return isMastodon(to) && ld || to == "misskey" && ld
	case "boost is recorded":
		return to == "my" || to == "misskey" && ld
	case "pin is recorded":
		return false
	}
	panic("unknown kind " + kind)
}

// takesCreateAnnounce tells whether the receiver takes an edit by the Announce of the post's Create. GoToSocial
// answers 404 for the URI of its Create.
func takesCreateAnnounce(from, to string) bool { return isMastodon(to) && from != "gotosocial" }

// takesRFC9421 tells whether the server verifies RFC 9421 signatures.
func takesRFC9421(to string) bool { return isMastodon(to) || to == "my" }

// mastodonCache is how long Mastodon serves the JSON of a post from its cache, edits or not.
const mastodonCache = 3 * time.Minute

// refetchers are the receivers that fetch an edited post again instead of trusting the forwarded Update.
var refetchers = []string{"my", "gotosocial"}

// takesDelayedEdit tells whether the receiver takes Mastodon's edit forwarded after mastodonCache.
func takesDelayedEdit(to string) bool { return to == "my" || to == "gotosocial" }

// relayedEdit tells whether the receiver takes the sender's edit through the relay itself, by the table of
// ADR-0007 §5: Misskey takes no edit, Akkoma refuses forwarded originals and sends the relay none, and the
// Mastodons and Misskey drop GoToSocial's edits, which it does not sign.
func relayedEdit(from, to string) bool {
	return to != "misskey" && to != "akkoma" && from != "akkoma" && (from != "gotosocial" || !isMastodon(to))
}
