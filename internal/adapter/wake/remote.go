// SPDX-License-Identifier: AGPL-3.0-only

package wake

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	port "github.com/mycroblog/relay/internal/app/wake"
)

// Message is a wake-up as it goes through a broker.
type Message struct {
	All   bool // for every process, not for one
	Topic port.Topic
}

// String is the message as text: what a transport sends.
func (m Message) String() string {
	if m.All {
		return "tell." + string(m.Topic)
	}
	return "wake." + string(m.Topic)
}

// ParseMessage reads what String wrote.
func ParseMessage(s string) (Message, bool) {
	kind, topic, ok := strings.Cut(s, ".")
	return Message{All: kind == "tell", Topic: port.Topic(topic)}, ok && topic != "" && (kind == "tell" || kind == "wake")
}

// Transport carries wake-ups between processes.
type Transport interface {
	// Publish sends the message.
	Publish(ctx context.Context, m Message) error
	// Listen receives the messages wanted until ctx ends or it fails. It calls ready once it receives, and got for
	// each message; got does not block. It may give messages that are not wanted.
	Listen(ctx context.Context, want []Message, ready func(), got func(Message)) error
}

const (
	publishTimeout = 5 * time.Second
	retryMin       = 500 * time.Millisecond
	retryMax       = 30 * time.Second
)

// Remote wakes the processes of the relay through a broker. The same wake-ups that wait to be published go as one.
// It listens to the topics for which the process has asked for a receiver, so that a process does not take a
// wake-up that it has no use for. Run must run for anything to go through.
type Remote struct {
	Transport Transport
	Logger    *slog.Logger

	local Memory

	mu      sync.Mutex
	pending map[Message]struct{}
	kick    chan struct{} // there are pending messages
	want    map[Message]struct{}
	changed chan struct{} // want has changed
}

var _ port.Bell = (*Remote)(nil)

// NewRemote returns a bell over the transport.
func NewRemote(t Transport, log *slog.Logger) *Remote {
	return &Remote{Transport: t, Logger: log, pending: map[Message]struct{}{}, kick: make(chan struct{}, 1),
		want: map[Message]struct{}{}, changed: make(chan struct{}, 1)}
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (r *Remote) publish(m Message) {
	r.mu.Lock()
	r.pending[m] = struct{}{}
	r.mu.Unlock()
	signal(r.kick)
}

func (r *Remote) listen(m Message) {
	r.mu.Lock()
	_, known := r.want[m]
	r.want[m] = struct{}{}
	r.mu.Unlock()
	if !known {
		signal(r.changed)
	}
}

// Wake implements port.Bell.
func (r *Remote) Wake(t port.Topic) { r.publish(Message{Topic: t}) }

// Woken implements port.Bell.
func (r *Remote) Woken(t port.Topic) <-chan struct{} {
	r.listen(Message{Topic: t})
	return r.local.Woken(t)
}

// Tell implements port.Bell. This process is told at once, whatever becomes of the broker.
func (r *Remote) Tell(t port.Topic) {
	r.local.Tell(t)
	r.publish(Message{All: true, Topic: t})
}

// Told implements port.Bell.
func (r *Remote) Told(t port.Topic, done <-chan struct{}) <-chan struct{} {
	c := r.local.Told(t, done)
	r.listen(Message{All: true, Topic: t})
	return c
}

// Run publishes and listens until ctx ends.
func (r *Remote) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { r.runPublish(ctx) })
	wg.Go(func() { r.runListen(ctx) })
	wg.Wait()
}

func (r *Remote) runPublish(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.kick:
		}
		r.Flush(ctx)
	}
}

// Flush publishes what waits to be, for a process that has the CPU only while it answers a request and so does not
// run Run (ADR-0013 §1).
func (r *Remote) Flush(ctx context.Context) {
	r.mu.Lock()
	ms := r.pending
	r.pending = map[Message]struct{}{}
	r.mu.Unlock()
	for m := range ms {
		pctx, cancel := context.WithTimeout(ctx, publishTimeout)
		err := r.Transport.Publish(pctx, m)
		cancel()
		if err != nil && ctx.Err() == nil {
			// Lost: whoever waits looks on its own after a while (ADR-0002 §7).
			r.Logger.WarnContext(ctx, "a wake-up was lost", "message", m.String(), "error", err)
		}
	}
}

func (r *Remote) runListen(ctx context.Context) {
	wait := retryMin
	for ctx.Err() == nil {
		select { // what has changed by now is read next: it is no reason to begin again
		case <-r.changed:
		default:
		}
		r.mu.Lock()
		want := slices.SortedFunc(maps.Keys(r.want), func(a, b Message) int { return strings.Compare(a.String(), b.String()) })
		r.mu.Unlock()
		if len(want) == 0 {
			select {
			case <-ctx.Done():
			case <-r.changed:
			}
			continue
		}
		lctx, cancel := context.WithCancel(ctx)
		failed := make(chan error, 1)
		ready := make(chan struct{}, 1)
		go func() { failed <- r.Transport.Listen(lctx, want, func() { signal(ready) }, r.got) }()
		again := false
		for !again {
			select {
			case <-ready:
				wait = retryMin
				// What was sent while nobody listened is lost: let those that wait look now.
				for _, m := range want {
					r.got(m)
				}
			case <-r.changed:
				cancel()
				<-failed //nolint:errcheck // it was told to end
				again = true
			case err := <-failed:
				again = true
				if ctx.Err() != nil {
					break
				}
				if err == nil {
					err = errors.New("the connection ended")
				}
				r.Logger.WarnContext(ctx, "wake-ups are not received; trying again", "error", err, "after", wait.String())
				select {
				case <-ctx.Done():
				case <-time.After(wait):
				}
				wait = min(2*wait, retryMax)
			}
		}
		cancel()
	}
}

func (r *Remote) got(m Message) {
	if m.All {
		r.local.Tell(m.Topic)
	} else {
		r.local.Wake(m.Topic)
	}
}
