// SPDX-License-Identifier: AGPL-3.0-only

// Package waketest holds the contract that every bell between processes keeps (ADR-0002 §7).
package waketest

import (
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/wake"
)

// arrive is how long a wake-up may take to arrive in a test; quiet, how long nothing must arrive.
const (
	arrive = 20 * time.Second
	quiet  = 300 * time.Millisecond
)

func received(c <-chan struct{}, d time.Duration) bool {
	select {
	case _, ok := <-c:
		return ok
	case <-time.After(d):
		return false
	}
}

func drain(cs ...<-chan struct{}) {
	for _, c := range cs {
		for received(c, quiet) {
		}
	}
}

// Bells checks bells that join processes of one relay: each call of join returns the bell of one more process.
func Bells(t *testing.T, join func(t *testing.T) wake.Bell) {
	a, b, c := join(t), join(t), join(t) // c never waits
	done := make(chan struct{})
	wa, wb := a.Woken(wake.Records), b.Woken(wake.Records)
	ta, tb := a.Told(wake.Participation, done), b.Told(wake.Participation, done)
	either := func() bool {
		select {
		case <-wa:
		case <-wb:
		case <-time.After(arrive):
			return false
		}
		return true
	}
	// Until both listen, what is sent may be lost.
	for deadline := time.Now().Add(3 * arrive); ; {
		c.Wake(wake.Records)
		c.Tell(wake.Participation)
		if received(ta, time.Second) && received(tb, time.Second) && either() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the bells do not join")
		}
	}
	drain(ta, tb, wa, wb)

	for range 5 {
		c.Wake(wake.Records)
		if !either() {
			t.Fatal("nobody woke")
		}
		drain(wa, wb)
	}
	if received(ta, 0) || received(tb, 0) {
		t.Fatal("a wake-up was told")
	}
	a.Tell(wake.Participation)
	if !received(ta, arrive) || !received(tb, arrive) {
		t.Fatal("not everyone was told")
	}
	drain(ta, tb)
	if received(wa, 0) || received(wb, 0) {
		t.Fatal("what was told woke")
	}
	b.Wake(wake.Responses) // nobody waits for it
	if received(wa, quiet) || received(wb, quiet) {
		t.Fatal("another topic woke")
	}
	close(done)
	for range ta { // closed once done is
	}
}
