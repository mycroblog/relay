//go:build interop

package interop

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
		// GoToSocial fetches again at most every two hours; it did right after `my` changed a post, and the
		// condition is not known. `my` took the edits of GoToSocial but not those of Mastodon, for reasons not
		// known either.
		return isMastodon(to) && ld || to == "gotosocial" && from == "my" || to == "my" && from == "gotosocial"
	case "Delete":
		return to == "my" || (isMastodon(to) || to == "misskey") && ld
	case "Update of the author":
		// Misskey cannot verify the signature of a Mastodon actor since 4.5: its JSON-LD safe mode refuses the
		// WebFinger context.
		return to == "my" || isMastodon(to) && ld || to == "misskey" && ld && !isMastodon(from)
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
