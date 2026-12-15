// SPDX-License-Identifier: AGPL-3.0-only

// Package wake is the port of the wake-ups (ADR-0002 §7): waking one that waits, and telling every process. Both
// may be lost; whoever waits also looks on its own after a while.
package wake

// Topic names what a wake-up is about.
type Topic string

// The topics.
const (
	Records       Topic = "records"       // a record was taken into the log: one worker delivers it
	Responses     Topic = "responses"     // a response to a participant was reserved
	Participation Topic = "participation" // the participants changed: every process drops what it keeps of them
	Attributes    Topic = "attributes"    // a record was taken into the log: one filler reads the attributes of its post
)

// Bell wakes and tells.
type Bell interface {
	// Wake wakes at least one of those that wait on the topic, in any process. It does not wait for the broker.
	Wake(t Topic)
	// Woken returns what receives a wake-up of the topic: one of the receivers gets each.
	Woken(t Topic) <-chan struct{}
	// Tell tells every process, this one too. It does not wait for the broker.
	Tell(t Topic)
	// Told returns a new receiver of what is told about the topic. It is closed once done is closed.
	Told(t Topic, done <-chan struct{}) <-chan struct{}
}
