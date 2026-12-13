// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/domain/delivery"
)

// Target is a participant as the delivery sees it. The delivery looks at the participation when it sends, not when
// the record was taken (behavior.md §5.1).
type Target struct {
	Host  string
	Inbox string
	Caps  delivery.Capabilities
	// Since is when the delivery to it started, by the database's clock: what was taken before is not sent
	// (behavior.md §6). Zero for one that is not a member of a group.
	Since time.Time
	// Sending tells that the delivery goes now; a member that does not take it is out of the group and keeps its
	// position until it does (ADR-0004 §4).
	Sending bool
	// Conditioned tells that it has a condition of its own (ADR-0008), which puts it in another group.
	Conditioned bool
}

// Member reports whether the target is in a group.
func (t Target) Member() bool { return !t.Since.IsZero() }

// Group returns the target's group.
func (t Target) Group() int { return delivery.GroupOf(t.Host, t.Conditioned) }

// Targets are the participants, by host: those that take the delivery and those that only send.
type Targets map[string]Target

// Members returns the members of a group.
func (ts Targets) Members(group int) []Target {
	var out []Target
	for _, t := range ts {
		if t.Member() && t.Group() == group {
			out = append(out, t)
		}
	}
	return out
}

// Sender returns the capabilities of the server that sent a record, as a sender.
func (ts Targets) Sender(host string) delivery.Capabilities {
	if t, ok := ts[host]; ok {
		return t.Caps
	}
	return delivery.Unknown
}

// TargetsTTL is how long the participants are kept in memory: told of a change or not, they are read again then
// (ADR-0002 §7).
const TargetsTTL = 5 * time.Second

// Directory keeps the participants in memory for a while.
type Directory struct {
	Load func(ctx context.Context) (Targets, error)
	Now  func() time.Time

	mu   sync.Mutex
	kept Targets
	at   time.Time
}

// Targets returns the participants.
func (d *Directory) Targets(ctx context.Context) (Targets, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if d.kept != nil && now.Sub(d.at) < TargetsTTL {
		return d.kept, nil
	}
	ts, err := d.Load(ctx)
	if err != nil {
		return nil, err
	}
	d.kept, d.at = ts, now
	return ts, nil
}

// Drop forgets what is kept: the participants changed.
func (d *Directory) Drop() {
	d.mu.Lock()
	d.kept = nil
	d.mu.Unlock()
}

func (d *Directory) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}
