// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/app/delivery"
)

// passTime is how long a pass takes up new work within a request: the round that is going then has its own end, and
// Pub/Sub waits ten minutes for the answer. Provisional until phase 9.
const passTime = 5 * time.Minute

// pass does the work of the delivery role within a request, where no loop can run beside the requests
// (project/architecture/behavior.md §9). In a process one pass runs at a time: a call that comes meanwhile waits for
// nothing, as the pass looks once more for what that call was about.
type pass struct {
	m    *modules
	wake func() // asks for another pass, for what is left
	stop <-chan struct{}

	mu      sync.Mutex
	running bool
	again   bool
}

func (p *pass) stopped() bool {
	select {
	case <-p.stop:
		return true
	default:
		return false
	}
}

// work does what waits to be done.
func (p *pass) work(ctx context.Context) error {
	p.mu.Lock()
	if p.running {
		p.again = true
		p.mu.Unlock()
		return nil
	}
	p.running = true
	p.mu.Unlock()
	end := time.Now().Add(passTime)
	for {
		left, err := p.once(ctx, end)
		p.mu.Lock()
		again := p.again
		p.again = false
		if err != nil || left || !again {
			p.running = false
			p.mu.Unlock()
			if left && err == nil { // after an error the caller calls again; a wake-up as well would double the calls each time
				p.wake()
			}
			return err
		}
		p.mu.Unlock()
	}
}

// once does everything that waits, each kind beside the others, until the end. It reports whether some is left.
func (p *pass) once(ctx context.Context, end time.Time) (left bool, err error) {
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	// No one tells this process that the participants changed: it listens only while it works.
	p.m.directory.Drop()
	// repeat does f while it finds something to do.
	repeat := func(f func() (bool, error)) {
		wg.Go(func() {
			for {
				if p.stopped() || time.Now().After(end) {
					mu.Lock()
					left = true
					mu.Unlock()
					return
				}
				did, err := f()
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					return
				}
				if !did {
					return
				}
			}
		})
	}
	repeat(func() (bool, error) { return p.m.responder.SendOne(ctx) })
	repeat(func() (bool, error) { n, err := p.m.reserver.Once(ctx); return n == delivery.ReserveBatch, err })
	// The attributes first: the groups with a condition wait for them.
	repeat(func() (bool, error) { return p.m.filler.Once(ctx) })
	for range delivery.Rounds {
		repeat(func() (bool, error) { return p.m.worker.Once(ctx, p.stop) })
	}
	wg.Wait()
	return left, errors.Join(errs...)
}

// patrol does what the loops of a process that always runs do now and then, and then the work.
func (p *pass) patrol(ctx context.Context) error {
	err := p.m.patrol.Once(ctx)
	p.m.sweeper.Sweep(ctx)
	p.m.software.ReadDue(ctx)
	return errors.Join(err, p.m.rotation.Once(ctx), p.work(ctx))
}
