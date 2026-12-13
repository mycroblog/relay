// SPDX-License-Identifier: AGPL-3.0-only

// Package participation decides the state of the servers that join the relay, and what to answer them
// (ADR-0006). It has no input or output: the caller gives it the current state, what arrived, and fresh IDs.
package participation

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Public is the audience that a Mastodon-style Follow targets.
const Public = "https://www.w3.org/ns/activitystreams#Public"

// Method is how a server joined (ADR-0006 §2).
type Method string

// The methods.
const (
	Mastodon Method = "mastodon" // a Follow of as:Public; the relay does not follow back
	LitePub  Method = "litepub"  // a Follow of the relay's actor; the relay follows back
)

// Approval is whether the relay lets the server join (ADR-0006 §4).
type Approval string

// The approvals. Left keeps the place of a server that left, so that the responses to it stay in order.
const (
	Pending  Approval = "pending"
	Accepted Approval = "accepted"
	Rejected Approval = "rejected"
	Left     Approval = "left"
)

// Delivery is whether the relay delivers to an accepted server (ADR-0006 §4).
type Delivery string

// The states of delivery.
const (
	NotDelivering  Delivery = ""                 // not accepted
	AwaitingAccept Delivery = "awaiting-accept"  // accepted, and the Accept is not delivered yet
	Delivering     Delivery = "delivering"       // the Accept was delivered (ADR-0006 §5)
	PausedOperator Delivery = "paused-operator"  // stopped by the operator
	PausedAuto     Delivery = "paused-automatic" // stopped because everything is refused (behavior §5.3)
)

// JoinMode is how the relay takes a new server (FR-102).
type JoinMode string

// The modes. Approval is the default (ADR-0006 §3).
const (
	ByApproval JoinMode = "approval"
	Open       JoinMode = "open"
)

// FollowBack is the relay's own Follow of a LitePub server's actor.
type FollowBack struct {
	ID string // a new one every time (ADR-0006 §4)
	// State is what the server answered; it does not change the participation (ADR-0006 §5).
	State string // "sent", "accepted", "rejected"
}

// Participant is one server.
type Participant struct {
	Host   string
	Actor  string // the server's actor that sent the Follow
	Inbox  string // where the relay delivers, chosen by the method (ADR-0006 §2)
	Method Method
	// FollowID is the id of the Follow that joined; an Undo must name it (FR-105).
	FollowID string
	// Follow is the Follow as it arrived; Accept and Reject embed it (ADR-0006 §5).
	Follow json.RawMessage

	Approval Approval
	Delivery Delivery
	// AcceptDelivered is true once an Accept of the accepted state reached the server.
	AcceptDelivered bool
	// FollowBack is the relay's Follow of the server's actor; nil when there is none.
	FollowBack *FollowBack
	// Version grows with every change that answers the server. A response of an older version is not sent,
	// except an Undo (ADR-0006 §5).
	Version int64
}

// Kind is the kind of a response.
type Kind string

// The kinds of response.
const (
	Accept Kind = "Accept"
	Reject Kind = "Reject"
	Follow Kind = "Follow" // the follow-back
	Undo   Kind = "Undo"   // of the follow-back
)

// Response is an activity to send to a server, reserved with the change that caused it (FR-106).
type Response struct {
	Kind    Kind
	Version int64
	Inbox   string
	Body    json.RawMessage
}

// Stale reports whether a response is of an older state than the participant's: such a response is not sent. An
// Undo always is: the Follow it takes back may have been sent.
func (r Response) Stale(p Participant) bool { return r.Kind != Undo && r.Version < p.Version }

// Relay is what the decisions need of the relay itself.
type Relay struct {
	Actor string // the relay's actor URI
	// NewID returns a fresh id for an activity of the relay.
	NewID func() string
}

// Actor is the part of the sender's actor document that joining needs.
type Actor struct {
	ID          string
	Type        string
	Inbox       string
	SharedInbox string
}

// FollowActivity is a Follow that arrived, signed by its sender's host.
type FollowActivity struct {
	ID     string
	Object string // as:Public, or the relay's actor
	Raw    json.RawMessage
}

// The refusals of a Follow. The relay answers them with a refusal of the request, and keeps nothing.
var (
	ErrNotServer = errors.New("only a server's actor may join (FR-104)")
	ErrTarget    = errors.New("the Follow is neither of as:Public nor of the relay")
	ErrNoInbox   = errors.New("the actor has no inbox")
)

// inbox chooses where to deliver: the shared inbox for Mastodon-style, the actor's own for LitePub, each falling
// back to the other (ADR-0006 §2). Akkoma's relay actor has a null inbox and a shared one.
func inbox(m Method, a Actor) string {
	first, second := a.SharedInbox, a.Inbox
	if m == LitePub {
		first, second = a.Inbox, a.SharedInbox
	}
	if first != "" {
		return first
	}
	return second
}

// OnFollow decides what a Follow does. current is nil when the host never joined.
func OnFollow(r Relay, current *Participant, a Actor, f FollowActivity, mode JoinMode) (Participant, []Response, error) {
	if a.Type != "Application" {
		return Participant{}, nil, fmt.Errorf("%w: the actor is a %s", ErrNotServer, a.Type)
	}
	var m Method
	switch f.Object {
	case Public, "as:Public", "Public":
		m = Mastodon
	case r.Actor:
		m = LitePub
	default:
		return Participant{}, nil, fmt.Errorf("%w: %q", ErrTarget, f.Object)
	}
	in := inbox(m, a)
	if in == "" {
		return Participant{}, nil, ErrNoInbox
	}
	p := Participant{Host: host(a.ID), Approval: Pending}
	if current != nil {
		p = *current
	}
	prev := p
	p.Actor, p.Inbox, p.Method, p.FollowID, p.Follow = a.ID, in, m, f.ID, f.Raw
	p.Version++

	switch prev.Approval {
	case Accepted:
		// Joined again: the new method and inbox, the Accept again, and the delivery as it was (ADR-0006 §4).
		return p, accepted(r, &p, &prev), nil
	case Rejected:
		return p, []Response{respond(r, p, Reject)}, nil
	}
	// New, pending, or left.
	p.Approval, p.Delivery, p.AcceptDelivered = Pending, NotDelivering, false
	if mode == Open {
		p.Approval, p.Delivery = Accepted, AwaitingAccept
		return p, accepted(r, &p, &prev), nil
	}
	return p, followBackUndone(r, &p), nil
}

// accepted answers an accepted participant: the Accept, and the follow-back that its method calls for. A
// follow-back that the server has not accepted is sent again with a new id: the earlier one may have been refused or
// lost, and a server joining again is the only way to have it sent again (ADR-0006 §4).
func accepted(r Relay, p, prev *Participant) []Response {
	out := []Response{respond(r, *p, Accept)}
	switch {
	case p.Method == LitePub && (p.FollowBack == nil || p.FollowBack.State != "accepted" || prev.Inbox != p.Inbox || prev.Actor != p.Actor):
		out = append(out, followBackUndone(r, p)...)
		p.FollowBack = &FollowBack{ID: r.NewID(), State: "sent"}
		out = append(out, Response{Kind: Follow, Version: p.Version, Inbox: p.Inbox, Body: follow(r, *p)})
	case p.Method == Mastodon:
		out = append(out, followBackUndone(r, p)...)
	}
	return out
}

// followBackUndone takes the follow-back back, when there is one.
func followBackUndone(r Relay, p *Participant) []Response {
	if p.FollowBack == nil {
		return nil
	}
	body := marshal(map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams", "id": r.NewID(), "type": "Undo", "actor": r.Actor,
		"to": []string{p.Actor}, "object": follow(r, *p),
	})
	p.FollowBack = nil
	return []Response{{Kind: Undo, Version: p.Version, Inbox: p.Inbox, Body: body}}
}

func follow(r Relay, p Participant) json.RawMessage {
	return marshal(map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams", "id": p.FollowBack.ID, "type": "Follow", "actor": r.Actor,
		"to": []string{p.Actor}, "object": p.Actor,
	})
}

// respond is an Accept or Reject that embeds the Follow as it arrived (ADR-0006 §5): Misskey reads its actor.
func respond(r Relay, p Participant, k Kind) Response {
	return Response{Kind: k, Version: p.Version, Inbox: p.Inbox, Body: marshal(map[string]any{
		"@context": "https://www.w3.org/ns/activitystreams", "id": r.NewID(), "type": string(k), "actor": r.Actor,
		"to": []string{p.Actor}, "object": p.Follow,
	})}
}

// ErrState means that the change does not apply to the participant as it is.
var ErrState = errors.New("the participant is not in a state for that")

// OnUndo decides what an Undo of a Follow does: it ends the participation only when it names the Follow that
// joined (FR-105). changed is false when it ends nothing.
func OnUndo(r Relay, p Participant, followID string) (next Participant, responses []Response, changed bool) {
	if p.Approval == Left || p.FollowID == "" || p.FollowID != followID {
		return p, nil, false
	}
	p.Version++
	responses = followBackUndone(r, &p)
	p.Approval, p.Delivery, p.AcceptDelivered = Left, NotDelivering, false
	return p, responses, true
}

// Approve is the operator's approval of a pending or rejected server: accepted, and answered.
func Approve(r Relay, p Participant) (Participant, []Response, error) {
	if p.Approval != Pending && p.Approval != Rejected {
		return p, nil, fmt.Errorf("%w: %s", ErrState, p.Approval)
	}
	prev := p
	p.Version++
	p.Approval, p.Delivery, p.AcceptDelivered = Accepted, AwaitingAccept, false
	return p, accepted(r, &p, &prev), nil
}

// Refuse is the operator's rejection of a pending server, revocation of an accepted one, or a block of its
// domain: rejected, and told so (ADR-0006 §3, §4).
func Refuse(r Relay, p Participant) (Participant, []Response, error) {
	if p.Approval != Pending && p.Approval != Accepted {
		return p, nil, fmt.Errorf("%w: %s", ErrState, p.Approval)
	}
	p.Version++
	responses := []Response{respond(r, p, Reject)}
	responses = append(responses, followBackUndone(r, &p)...)
	p.Approval, p.Delivery, p.AcceptDelivered = Rejected, NotDelivering, false
	return p, responses, nil
}

// Pause is the operator's stop of the delivery to an accepted server.
func Pause(p Participant) (Participant, error) {
	if p.Approval != Accepted {
		return p, fmt.Errorf("%w: %s", ErrState, p.Approval)
	}
	p.Delivery = PausedOperator
	return p, nil
}

// Resume takes back a stop, by the operator or automatic. Delivery starts again at once if the Accept was
// delivered, and otherwise once it is.
func Resume(p Participant) (Participant, error) {
	if p.Approval != Accepted || (p.Delivery != PausedOperator && p.Delivery != PausedAuto) {
		return p, fmt.Errorf("%w: %s, %s", ErrState, p.Approval, p.Delivery)
	}
	p.Delivery = AwaitingAccept
	if p.AcceptDelivered {
		p.Delivery = Delivering
	}
	return p, nil
}

// PauseAuto is the automatic stop of the delivery to a server that refuses everything (behavior §5.3).
func PauseAuto(p Participant) (Participant, error) {
	if p.Approval != Accepted || p.Delivery != Delivering {
		return p, fmt.Errorf("%w: %s, %s", ErrState, p.Approval, p.Delivery)
	}
	p.Delivery = PausedAuto
	return p, nil
}

// Delivered records that a response reached the server. The delivery starts once the Accept of the state in force
// is delivered (ADR-0006 §5).
func Delivered(p Participant, r Response) Participant {
	if r.Kind != Accept || r.Version != p.Version || p.Approval != Accepted {
		return p
	}
	p.AcceptDelivered = true
	if p.Delivery == AwaitingAccept {
		p.Delivery = Delivering
	}
	return p
}

// FollowBackAnswered records the server's Accept or Reject of the relay's follow-back. It does not change the
// participation (ADR-0006 §5).
func FollowBackAnswered(p Participant, followID string, accepted bool) (Participant, bool) {
	if p.FollowBack == nil || p.FollowBack.ID != followID {
		return p, false
	}
	fb := *p.FollowBack
	fb.State = "rejected"
	if accepted {
		fb.State = "accepted"
	}
	p.FollowBack = &fb
	return p, true
}

func marshal(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps of strings and raw JSON are marshalled
	}
	return b
}

func host(uri string) string {
	rest, ok := strings.CutPrefix(uri, "https://")
	if !ok {
		return ""
	}
	h, _, _ := strings.Cut(rest, "/")
	return strings.ToLower(h)
}
