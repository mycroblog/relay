// SPDX-License-Identifier: AGPL-3.0-only

package limits

import (
	"context"
	"sync"
	"time"

	port "github.com/mycroblog/relay/internal/app/limits"
)

// MemorySlots are slots in the process's memory: right for a relay that runs as one process. A holder in the same
// process does not vanish without releasing, so hold is not needed.
type MemorySlots struct {
	mu   sync.Mutex
	keys map[string]*slots
}

type slots struct {
	used    int
	users   int // that hold or wait
	changed chan struct{}
}

var _ port.Slots = (*MemorySlots)(nil)

// Acquire implements port.Slots.
func (m *MemorySlots) Acquire(ctx context.Context, key string, n int, _ time.Duration) (func(), error) {
	n = max(n, 1)
	m.mu.Lock()
	if m.keys == nil {
		m.keys = map[string]*slots{}
	}
	s := m.keys[key]
	if s == nil {
		s = &slots{changed: make(chan struct{})}
		m.keys[key] = s
	}
	s.users++
	for s.used >= n {
		changed := s.changed
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			m.mu.Lock()
			m.leave(key, s)
			m.mu.Unlock()
			return nil, ctx.Err()
		case <-changed:
		}
		m.mu.Lock()
	}
	s.used++
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			s.used--
			close(s.changed)
			s.changed = make(chan struct{})
			m.leave(key, s)
		})
	}, nil
}

func (m *MemorySlots) leave(key string, s *slots) {
	s.users--
	if s.users == 0 {
		delete(m.keys, key)
	}
}
