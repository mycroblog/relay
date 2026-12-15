// SPDX-License-Identifier: AGPL-3.0-only

// Package intake holds the decisions of the intake (ADR-0011): which activities are relayed, whose they are, and
// what a record says of them.
package intake

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// Sender is the participant that sent an activity.
type Sender struct {
	Host        string
	ServerActor string // the actor that joined: the server's own
}

// Decision is what the intake reads of an activity that it relays.
type Decision struct {
	Kind       kernel.Kind
	Activity   string // the activity's id
	Actor      string
	Object     string // see kernel.Record
	Visibility kernel.Visibility
	// Post holds the attributes of a post carried whole by a Create or Update; nil when the post is only a URI.
	Post *filter.Attributes
}

// Drop is why an activity is not relayed. The sender still gets a success (ADR-0011 §1).
type Drop string

// The reasons. The first are read from the activity; the rest are decided with the state of the intake.
const (
	Unsupported Drop = "unsupported" // a type that is not relayed
	NotPublic   Drop = "not-public"  // addressed to fewer than the public
	NotOwn      Drop = "not-own"     // its hosts differ, or it acts on what is not the author's
	NotURI      Drop = "not-uri"     // a boost whose post is not a URI
	Blocked     Drop = "blocked"     // about a post of a blocked domain (FR-107)
	Overtaken   Drop = "overtaken"   // a Create or edit of what was deleted before (ADR-0011 §3)
	Condition   Drop = "condition"   // fails the relay's condition (FR-231)
)

// The largest activity taken, and the longest id in it: what a database's index and a broker's message hold. A longer
// id is refused for good, not asked for again (ADR-0011 §4). Provisional until phase 9.
const (
	MaxActivity = 1 << 20
	MaxURI      = 2048
)

// ErrMalformed means that the activity is not of a form that the intake reads: no id, no type or no actor.
var ErrMalformed = errors.New("the activity is malformed")

// Public is the public collection, in the forms that implementations write.
var Public = []string{"https://www.w3.org/ns/activitystreams#Public", "as:Public", "Public"}

// actorTypes are the types of actors (ActivityStreams 2.0 §3.2).
var actorTypes = []string{"Application", "Group", "Organization", "Person", "Service"}

// likeTypes are the types of likes and reactions: Like (Mastodon, Misskey), EmojiReact (Pleroma, Akkoma).
var likeTypes = []string{"Like", "EmojiReact"}

type activity struct {
	ID     string          `json:"id"`
	Type   json.RawMessage `json:"type"`
	Actor  json.RawMessage `json:"actor"`
	Object json.RawMessage `json:"object"`
	Target json.RawMessage `json:"target"`
	To     json.RawMessage `json:"to"`
	Cc     json.RawMessage `json:"cc"`
}

type object struct {
	ID           string          `json:"id"`
	Type         json.RawMessage `json:"type"`
	Actor        json.RawMessage `json:"actor"`
	AttributedTo json.RawMessage `json:"attributedTo"`
	To           json.RawMessage `json:"to"`
	Cc           json.RawMessage `json:"cc"`
	Tag          json.RawMessage `json:"tag"`
	ContentMap   map[string]any  `json:"contentMap"`
}

// Classify decides whether an activity from the sender is relayed, and reads what its record says (ADR-0011 §1).
// The signer was checked before: it is the actor, or the sender's own actor on the same host.
func Classify(body []byte, from Sender) (Decision, Drop, error) {
	var a activity
	if err := json.Unmarshal(body, &a); err != nil {
		return Decision{}, "", fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	actor := Ref(a.Actor)
	types := names(a.Type)
	if a.ID == "" || len(types) == 0 || Host(actor) == "" {
		return Decision{}, "", fmt.Errorf("%w: an activity needs an id, a type and an https actor", ErrMalformed)
	}
	d := Decision{Activity: a.ID, Actor: actor}
	if len(a.ID) > MaxURI || len(actor) > MaxURI || len(Ref(a.Object)) > MaxURI {
		return Decision{}, "", fmt.Errorf("%w: an id is longer than %d bytes", ErrMalformed, MaxURI)
	}
	if Host(a.ID) != Host(actor) || Host(actor) != from.Host {
		return d, NotOwn, nil
	}
	obj, embedded := readObject(a.Object)
	d.Object = Ref(a.Object)
	if d.Object == "" && !slices.Contains(types, "Move") {
		return d, "", fmt.Errorf("%w: the activity has no object", ErrMalformed)
	}
	switch {
	case slices.Contains(types, "Create"):
		return post(d, kernel.Create, a, obj, embedded)
	case slices.Contains(types, "Update"):
		if d.Object == actor {
			d.Kind = kernel.ActorUpdate
			return d, "", nil
		}
		if embedded && overlap(names(obj.Type), actorTypes) {
			d.Kind = kernel.ActorUpdate
			return d, NotOwn, nil
		}
		return post(d, kernel.Update, a, obj, embedded)
	case slices.Contains(types, "Delete"):
		d.Kind = kernel.Delete
		if d.Object == actor {
			d.Kind = kernel.ActorDelete
		} else if Host(d.Object) != Host(actor) {
			return d, NotOwn, nil
		}
		return d, "", nil
	case slices.Contains(types, "Announce"):
		if actor == from.ServerActor {
			// Akkoma's relay: only posts of its own host, so that a post that another relay brought stops here.
			d.Kind = kernel.ServerBoost
			if Host(d.Object) != from.Host {
				return d, NotOwn, nil
			}
			return d, "", nil
		}
		d.Kind = kernel.Boost
		if embedded || Host(d.Object) == "" {
			return d, NotURI, nil
		}
		return addressed(d, a, object{})
	case slices.Contains(types, "Move"):
		d.Kind, d.Object = kernel.Move, actor
		if Ref(a.Object) != actor {
			return d, NotOwn, nil
		}
		return d, "", nil
	case slices.Contains(types, "Add"), slices.Contains(types, "Remove"):
		d.Kind = kernel.Pin
		if slices.Contains(types, "Remove") {
			d.Kind = kernel.Unpin
		}
		if Host(d.Object) != Host(actor) || Host(Ref(a.Target)) != Host(actor) {
			return d, NotOwn, nil
		}
		return d, "", nil
	case overlap(types, likeTypes):
		d.Kind = kernel.Like
		if Host(d.Object) == "" {
			return d, NotURI, nil
		}
		return d, "", nil
	case slices.Contains(types, "Undo"):
		d.Kind = kernel.Undo
		if embedded {
			inner := names(obj.Type)
			if !slices.Contains(inner, "Announce") && !overlap(inner, likeTypes) {
				return d, Unsupported, nil
			}
			if Ref(obj.Actor) != actor {
				return d, NotOwn, nil
			}
		}
		if Host(d.Object) != Host(actor) {
			return d, NotOwn, nil
		}
		return d, "", nil
	}
	return d, Unsupported, nil
}

// post decides a Create or an edit of a post: the post is the author's, and addressed to the public.
func post(d Decision, kind kernel.Kind, a activity, obj object, embedded bool) (Decision, Drop, error) {
	d.Kind = kind
	if Host(d.Object) != Host(d.Actor) {
		return d, NotOwn, nil
	}
	if embedded {
		if by := refs(obj.AttributedTo); len(by) > 0 && !slices.Contains(by, d.Actor) {
			return d, NotOwn, nil
		}
		d.Post = attributes(obj)
	}
	return addressed(d, a, obj)
}

// addressed sets the visibility from the activity's addressing, or the object's when the activity has none, and
// drops what is narrower than unlisted (ADR-0011 §1).
func addressed(d Decision, a activity, obj object) (Decision, Drop, error) {
	to, cc := refs(a.To), refs(a.Cc)
	if len(to) == 0 && len(cc) == 0 {
		to, cc = refs(obj.To), refs(obj.Cc)
	}
	switch {
	case overlap(to, Public):
		d.Visibility = kernel.Public
	case overlap(cc, Public):
		d.Visibility = kernel.Unlisted
	default:
		return d, NotPublic, nil
	}
	return d, "", nil
}

// attributes reads the hashtags and languages of a post (ADR-0008 §1). The languages are the keys of contentMap.
func attributes(obj object) *filter.Attributes {
	var tags []string
	for _, raw := range list(obj.Tag) {
		var t struct {
			Type json.RawMessage `json:"type"`
			Name string          `json:"name"`
		}
		if json.Unmarshal(raw, &t) == nil && slices.Contains(names(t.Type), "Hashtag") {
			tags = append(tags, t.Name)
		}
	}
	langs := make([]string, 0, len(obj.ContentMap))
	for l := range obj.ContentMap {
		langs = append(langs, l)
	}
	a := filter.NewAttributes(tags, langs)
	return &a
}

func readObject(raw json.RawMessage) (object, bool) {
	var o object
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &o) != nil {
		return object{}, false
	}
	return o, true
}

// Ref reads a reference: a string, or an object with an id.
func Ref(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.ID
	}
	return ""
}

// list reads a value that is one item or an array of them.
func list(raw json.RawMessage) []json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var many []json.RawMessage
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return []json.RawMessage{raw}
}

// refs reads the references of a value that is one or an array.
func refs(raw json.RawMessage) []string {
	var out []string
	for _, r := range list(raw) {
		if s := Ref(r); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// names reads a type: a string or an array of them.
func names(raw json.RawMessage) []string {
	var out []string
	for _, r := range list(raw) {
		var s string
		if json.Unmarshal(r, &s) == nil && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func overlap(a, b []string) bool {
	return slices.ContainsFunc(a, func(s string) bool { return slices.Contains(b, s) })
}

// Host returns the host of an https URI in lower case, or "" for any other.
func Host(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
