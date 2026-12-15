// SPDX-License-Identifier: AGPL-3.0-only

package wake_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/adapter/wake"
	port "github.com/mycroblog/relay/internal/app/wake"
)

func received(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestMemory(t *testing.T) {
	var m wake.Memory
	a, b := m.Woken(port.Records), m.Woken(port.Records)
	m.Wake(port.Records)
	m.Wake(port.Records) // folds into the one waiting
	if !received(a) || received(b) {
		t.Fatal("one wake-up for one receiver")
	}
	if received(m.Woken(port.Responses)) {
		t.Fatal("another topic")
	}
	done := make(chan struct{})
	x, y := m.Told(port.Participation, done), m.Told(port.Participation, done)
	m.Tell(port.Participation)
	if !received(x) || !received(y) {
		t.Fatal("told to everyone")
	}
	close(done)
	for range x { // ends: the receiver is closed
	}
	for range y {
	}
	m.Tell(port.Participation) // no one listens: nothing blocks
}
