//go:build interop

package interop

import (
	"context"
	"testing"
	"time"
)

// TestJoin: every server joins in the way ADR-0006 expects of it, from an Application, and takes the Accept.
func TestJoin(t *testing.T) {
	litePub := map[string]bool{"akkoma": true, "gotosocial": true}
	for _, n := range names() {
		s := e.servers[n]
		p := e.relay.Participant(s.host)
		if p.ActorType != "Application" {
			t.Errorf("%s follows from a %s", n, p.ActorType)
		}
		if p.LitePub != litePub[n] {
			t.Errorf("%s: LitePub = %t", n, p.LitePub)
		}
		target := e.relay.Inbox()
		if p.LitePub {
			target = e.relay.Actor()
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		err := poll(ctx, func() (bool, error) {
			v, err := s.read(ctx, s.joined, target)
			return v == "1", err
		})
		cancel()
		if err != nil {
			t.Errorf("%s does not hold the relay for accepted: %v", n, err)
		}
		report.notef("%s follows from %s (%s), deliveries go to %s, the relay's own Follow is %q", n, p.Actor, p.ActorType, p.Inbox, p.FollowBack)
	}
}
