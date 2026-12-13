// SPDX-License-Identifier: AGPL-3.0-only

package outbound

import (
	"context"
	"sync"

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
