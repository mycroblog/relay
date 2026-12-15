// SPDX-License-Identifier: AGPL-3.0-only

// Package limits holds the adapters of the shared limits. Memory keeps them in one process: right for a relay
// that runs as one process.
package limits

import (
	"context"
	"sync"
	"time"

	port "github.com/mycroblog/relay/internal/app/limits"
)

// maxKeys bounds what Memory keeps; past it, the buckets that are full again are dropped.
const maxKeys = 100000

// Memory is a limiter in the process's memory: a token bucket per key.
type Memory struct {
	Now func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
	rate   port.Rate
}

var _ port.Limiter = (*Memory)(nil)

// Allow implements port.Limiter.
func (m *Memory) Allow(_ context.Context, key string, r port.Rate) (bool, error) {
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.buckets == nil {
		m.buckets = map[string]*bucket{}
	}
	b := m.buckets[key]
	if b == nil {
		if len(m.buckets) >= maxKeys {
			m.sweep(now)
		}
		b = &bucket{tokens: float64(r.Burst), at: now, rate: r}
		m.buckets[key] = b
	}
	b.refill(now)
	b.rate = r // it changes when the processes that share it do
	if b.tokens < 1 {
		return false, nil
	}
	b.tokens--
	return true, nil
}

func (b *bucket) refill(now time.Time) {
	if b.rate.Every > 0 {
		b.tokens = min(float64(b.rate.Burst), b.tokens+float64(now.Sub(b.at))/float64(b.rate.Every))
	}
	b.at = now
}

func (m *Memory) sweep(now time.Time) {
	for k, b := range m.buckets {
		b.refill(now)
		if b.tokens >= float64(b.rate.Burst) {
			delete(m.buckets, k)
		}
	}
}
