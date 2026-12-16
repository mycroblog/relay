// SPDX-License-Identifier: AGPL-3.0-only

package outbound

import (
	"context"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// Schemes remembers, per host, the form of HTTP signature that the host took last (ADR-0005 §3). A host that is not
// known takes draft-cavage.
type Schemes interface {
	Scheme(ctx context.Context, host string) (signature.Scheme, error)
	Remember(ctx context.Context, host string, s signature.Scheme) error
}

// MemorySchemes keeps the schemes in memory, for tests.
type MemorySchemes struct {
	mu sync.Mutex
	m  map[string]signature.Scheme
}

// Scheme implements Schemes.
func (m *MemorySchemes) Scheme(_ context.Context, host string) (signature.Scheme, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.m[host]; ok {
		return s, nil
	}
	return signature.Cavage, nil
}

// Remember implements Schemes.
func (m *MemorySchemes) Remember(_ context.Context, host string, s signature.Scheme) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.m == nil {
		m.m = map[string]signature.Scheme{}
	}
	m.m[host] = s
	return nil
}

// SchemesTTL is how long a process goes on with a scheme that it read: that another process learned another one is
// seen after it, and costs a second request until then.
const SchemesTTL = 10 * time.Minute

// CachedSchemes keeps in memory what it reads, so that a send costs no read of the database.
type CachedSchemes struct {
	Schemes

	mu sync.Mutex
	m  map[string]cachedScheme
}

type cachedScheme struct {
	scheme signature.Scheme
	until  time.Time
}

// Scheme implements Schemes.
func (c *CachedSchemes) Scheme(ctx context.Context, host string) (signature.Scheme, error) {
	now := time.Now()
	c.mu.Lock()
	v, ok := c.m[host]
	c.mu.Unlock()
	if ok && now.Before(v.until) {
		return v.scheme, nil
	}
	s, err := c.Schemes.Scheme(ctx, host)
	if err == nil {
		c.keep(host, s, now)
	}
	return s, err
}

// Remember implements Schemes.
func (c *CachedSchemes) Remember(ctx context.Context, host string, s signature.Scheme) error {
	if err := c.Schemes.Remember(ctx, host, s); err != nil {
		return err
	}
	c.keep(host, s, time.Now())
	return nil
}

// maxSchemes bounds what is kept: more hosts than take part are asked only while keys are fetched.
const maxSchemes = 100_000

func (c *CachedSchemes) keep(host string, s signature.Scheme, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= maxSchemes {
		c.m = map[string]cachedScheme{}
	}
	c.m[host] = cachedScheme{s, now.Add(SchemesTTL)}
}
