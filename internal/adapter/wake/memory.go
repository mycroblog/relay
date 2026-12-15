// SPDX-License-Identifier: AGPL-3.0-only

// Package wake holds the adapters of the wake-ups. Memory is within the process: telling every process works only
// when the relay runs as one (ADR-0002 §7).
package wake

import (
	"sync"

	port "github.com/mycroblog/relay/internal/app/wake"
)

// Memory wakes within the process.
type Memory struct {
	mu    sync.Mutex
	woken map[port.Topic]chan struct{}
	told  map[port.Topic]map[chan struct{}]struct{}
}

var _ port.Bell = (*Memory)(nil)

func (m *Memory) channel(t port.Topic) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.woken == nil {
		m.woken = map[port.Topic]chan struct{}{}
	}
	c := m.woken[t]
	if c == nil {
		c = make(chan struct{}, 1)
		m.woken[t] = c
	}
	return c
}

// Wake implements port.Bell.
func (m *Memory) Wake(t port.Topic) {
	select {
	case m.channel(t) <- struct{}{}:
	default: // one is waiting to be received already
	}
}

// Woken implements port.Bell.
func (m *Memory) Woken(t port.Topic) <-chan struct{} { return m.channel(t) }

// Tell implements port.Bell.
func (m *Memory) Tell(t port.Topic) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for c := range m.told[t] {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Told implements port.Bell.
func (m *Memory) Told(t port.Topic, done <-chan struct{}) <-chan struct{} {
	c := make(chan struct{}, 1)
	m.mu.Lock()
	if m.told == nil {
		m.told = map[port.Topic]map[chan struct{}]struct{}{}
	}
	if m.told[t] == nil {
		m.told[t] = map[chan struct{}]struct{}{}
	}
	m.told[t][c] = struct{}{}
	m.mu.Unlock()
	go func() {
		<-done
		m.mu.Lock()
		delete(m.told[t], c)
		close(c) // nobody sends any more: Tell sends under the lock, to those in the set
		m.mu.Unlock()
	}()
	return c
}
