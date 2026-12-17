// SPDX-License-Identifier: AGPL-3.0-only

// Package waketest holds the contract that every bell between processes keeps (ADR-0002 §7).
package waketest

import (
	"context"
	"sync"
	"testing"

	"github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/domain/kernel/kerneltest"
)

// Bell is a bell that joins the others while it runs.
type Bell interface {
	wake.Bell
	Run(ctx context.Context)
}

func rang(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// Bells checks bells that join processes of one relay: each call of open returns the bell of one more process.
func Bells(t *testing.T, open func(t *testing.T) Bell) {
	a, b, c := open(t), open(t), open(t) // c never waits
	done := make(chan struct{})
	type ears struct{ woken, told, wokenByTell, toldByWake, other <-chan struct{} }
	listen := func(b Bell) ears {
		return ears{
			woken: b.Woken(wake.Records), toldByWake: b.Told(wake.Records, done),
			told: b.Told(wake.Participation, done), wokenByTell: b.Woken(wake.Participation),
			other: b.Woken(wake.Attributes),
		}
	}
	// They run only once they know what to listen to. Each lets all of its own look when it begins to listen: from
	// then on it hears everything.
	ea, eb := listen(a), listen(b)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	t.Cleanup(func() { cancel(); running.Wait() })
	for _, x := range []Bell{a, b, c} {
		running.Go(func() { x.Run(ctx) })
	}
	for _, e := range []ears{ea, eb} {
		for _, ear := range []<-chan struct{}{e.woken, e.told, e.wokenByTell, e.toldByWake, e.other} {
			kerneltest.Receive(t, "the process listens", ear)
		}
	}

	for range 5 {
		c.Wake(wake.Records)
		kerneltest.Either(t, "one wakes", ea.woken, eb.woken)
	}
	a.Tell(wake.Participation)
	kerneltest.Receive(t, "the one that tells is told", ea.told)
	kerneltest.Receive(t, "the other is told", eb.told)
	b.Wake(wake.Responses) // nobody waits for it
	c.Wake(wake.Records)
	kerneltest.Either(t, "one wakes", ea.woken, eb.woken)

	for _, e := range []ears{ea, eb} {
		if rang(e.toldByWake) {
			t.Error("a wake-up was told")
		}
		if rang(e.wokenByTell) {
			t.Error("what was told woke")
		}
		if rang(e.other) {
			t.Error("another topic woke")
		}
	}
	close(done)
	for range ea.told { // closed once done is
	}
}
