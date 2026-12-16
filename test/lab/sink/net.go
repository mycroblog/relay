// SPDX-License-Identifier: AGPL-3.0-only

package sink

import (
	"context"
	"encoding/binary"
	"io"
	"math/bits"
	mathrand "math/rand/v2"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func chance(n int) bool { return mathrand.IntN(n) == 0 } //nolint:gosec // G404: for a test

// names answers DNS: the names of the lab lead to the sink, and Docker's own server answers the rest.
func (s *Sink) names(ctx context.Context) error {
	c, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp", ":53")
	if err != nil {
		return err
	}
	buf := make([]byte, 1500)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			return err
		}
		q := append([]byte(nil), buf[:n]...)
		name, kind, end := question(q)
		if end == 0 {
			continue
		}
		if !strings.HasSuffix(name, "."+Domain) {
			go func() {
				if a := forward(ctx, q); a != nil {
					_, _ = c.WriteTo(a, from)
				}
			}()
			continue
		}
		a := append([]byte(nil), q[:end]...)
		a[2], a[3] = 0x84, 0x00 // an answer, with authority
		copy(a[4:12], []byte{0, 1, 0, 0, 0, 0, 0, 0})
		if kind == 1 { // A
			a[7] = 1
			a = append(a, 0xc0, 12, 0, 1, 0, 1, 0, 0, 1, 44, 0, 4)
			a = append(a, s.ip.To4()...)
		}
		_, _ = c.WriteTo(a, from)
	}
}

// question reads the first question of a query; end is where it ends, 0 when there is none.
func question(q []byte) (name string, kind uint16, end int) {
	if len(q) < 17 {
		return "", 0, 0
	}
	var labels []string
	i := 12
	for i < len(q) && q[i] != 0 {
		n := int(q[i])
		if i+1+n > len(q) {
			return "", 0, 0
		}
		labels = append(labels, strings.ToLower(string(q[i+1:i+1+n])))
		i += 1 + n
	}
	if i+5 > len(q) {
		return "", 0, 0
	}
	return strings.Join(labels, "."), binary.BigEndian.Uint16(q[i+1:]), i + 5
}

func forward(ctx context.Context, q []byte) []byte {
	c, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "udp", "127.0.0.11:53")
	if err != nil {
		return nil
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write(q); err != nil {
		return nil
	}
	buf := make([]byte, 1500)
	n, err := c.Read(buf)
	if err != nil {
		return nil
	}
	return buf[:n]
}

// proxy carries connections to what the relay depends on, until it is cut.
type proxy struct {
	l     net.Listener
	to    string
	mu    sync.Mutex
	cut   bool
	conns map[net.Conn]struct{}
}

func newProxy(listen, to string) (*proxy, error) {
	l, err := net.Listen("tcp", ":"+listen) //nolint:noctx,gosec // G102: in a container; for as long as the process
	return &proxy{l: l, to: to, conns: map[net.Conn]struct{}{}}, err
}

func (p *proxy) run() {
	for {
		c, err := p.l.Accept()
		if err != nil {
			return
		}
		go p.carry(c)
	}
}

func (p *proxy) add(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cut {
		return false
	}
	p.conns[c] = struct{}{}
	return true
}

func (p *proxy) drop(c net.Conn) {
	_ = c.Close()
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

func (p *proxy) carry(a net.Conn) {
	defer p.drop(a)
	if !p.add(a) {
		return
	}
	b, err := net.DialTimeout("tcp", p.to, 5*time.Second) //nolint:noctx // as above
	if err != nil {
		return
	}
	defer p.drop(b)
	if !p.add(b) {
		return
	}
	done := make(chan struct{}, 2)
	pipe := func(to, from net.Conn) { _, _ = io.Copy(to, from); done <- struct{}{} }
	go pipe(a, b)
	go pipe(b, a)
	<-done
}

// set cuts the proxy, with every connection, or opens it again.
func (p *proxy) set(cut bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = cut
	if cut {
		for c := range p.conns {
			_ = c.Close()
		}
	}
}

// histogram keeps durations in steps of a sixteenth of their power of two.
type histogram struct{ n [1024]atomic.Int64 }

func (h *histogram) add(d time.Duration) {
	v := uint64(max(d.Microseconds(), 16))
	e := bits.Len64(v) - 5
	h.n[min(e*16+int(v>>e)-16, len(h.n)-1)].Add(1) //nolint:gosec // G115: five bits
}

func (h *histogram) reset() {
	for i := range h.n {
		h.n[i].Store(0)
	}
}

// quantiles returns the durations, in milliseconds, under which the shares of what was added lie.
func (h *histogram) quantiles(qs ...float64) []float64 {
	var all int64
	for i := range h.n {
		all += h.n[i].Load()
	}
	out := make([]float64, len(qs))
	for k, q := range qs {
		var sum int64
		for i := range h.n {
			n := h.n[i].Load()
			sum += n
			if n > 0 && float64(sum) >= q*float64(all) {
				out[k] = float64(uint64(i%16+17)<<(i/16)) / 1000
				break
			}
		}
	}
	return out
}
