// SPDX-License-Identifier: AGPL-3.0-only

// Package outbound is the component that every request to another server goes through (ADR-0012). It reaches
// https on port 443 only, checks every address it connects to after the name is resolved and after every
// redirect, bounds what comes back, and reuses connections over HTTP/2.
package outbound

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	port "github.com/mycroblog/relay/internal/app/outbound"
)

// The limits. Provisional until the measurements of phase 9 set them (project/plan/implementation.md).
const (
	fetchMaxBody     = 1 << 20  // Mastodon reads at most 1 MiB of a fetched document
	deliverMaxBody   = 4 << 10  // a delivery needs only the status; the rest is for the operator's eyes
	maxHeaderBytes   = 64 << 10 // the response's header
	fetchTimeout     = 15 * time.Second
	deliverTimeout   = 30 * time.Second
	maxRedirects     = 3
	fetchesAtOnce    = 64 // fetches at a time over all hosts (ADR-0012 §7)
	fetchesPerHost   = 4  // and to one host
	idleConnsPerHost = 8
	dialTimeout      = 5 * time.Second
)

// Resolver resolves names to addresses.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Options configure the client.
type Options struct {
	UserAgent string
	// AllowPrivate lets the client reach addresses that are not public. Only for tests (ADR-0012 §2); the process
	// warns at start when it is set.
	AllowPrivate bool

	// For tests: where names resolve, which addresses count as public, the port that a URL's 443 is dialled at,
	// and the trusted roots.
	Resolver Resolver
	Public   func(netip.Addr) bool
	DialPort string
	RootCAs  *x509.CertPool
}

// Client implements the outbound port.
type Client struct {
	opts   Options
	http   *http.Client
	global chan struct{}

	mu    sync.Mutex
	hosts map[string]*hostSlots
}

type hostSlots struct {
	slots chan struct{}
	users int
}

var _ port.Client = (*Client)(nil)

// New returns a client.
func New(opts Options) *Client {
	if opts.Resolver == nil {
		opts.Resolver = net.DefaultResolver
	}
	if opts.Public == nil {
		opts.Public = Public
	}
	if opts.DialPort == "" {
		opts.DialPort = "443"
	}
	c := &Client{opts: opts, global: make(chan struct{}, fetchesAtOnce), hosts: map[string]*hostSlots{}}
	transport := &http.Transport{
		Proxy:                  nil, // the checks are on the addresses that the client itself connects to
		DialContext:            c.dial,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: opts.RootCAs},
		ForceAttemptHTTP2:      true,
		MaxIdleConnsPerHost:    idleConnsPerHost,
		IdleConnTimeout:        90 * time.Second,
		TLSHandshakeTimeout:    10 * time.Second,
		MaxResponseHeaderBytes: maxHeaderBytes,
	}
	c.http = &http.Client{Transport: transport, CheckRedirect: checkRedirect}
	return c
}

// Close drops the idle connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// checkURL refuses any URL that is not https on port 443 (ADR-0012 §2).
func checkURL(u *url.URL) error {
	switch {
	case u == nil:
		return fmt.Errorf("%w: no URL", port.ErrForbidden)
	case u.Scheme != "https":
		return fmt.Errorf("%w: the scheme %q", port.ErrForbidden, u.Scheme)
	case u.User != nil:
		return fmt.Errorf("%w: a URL with credentials", port.ErrForbidden)
	case u.Hostname() == "":
		return fmt.Errorf("%w: no host", port.ErrForbidden)
	case u.Port() != "" && u.Port() != "443":
		return fmt.Errorf("%w: the port %s", port.ErrForbidden, u.Port())
	}
	return nil
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if via[0].Method != http.MethodGet {
		return http.ErrUseLastResponse // a POST is not followed (ADR-0012 §4); its 3xx is its answer
	}
	if len(via) > maxRedirects {
		return fmt.Errorf("%w: more than %d", port.ErrRedirects, maxRedirects)
	}
	return checkURL(req.URL)
}

// dial resolves the name, refuses the addresses that are not public, and connects to the first that answers. The
// address checked is the address connected to: nothing resolves the name again in between (ADR-0012 §3).
func (c *Client) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, p, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if p != "443" {
		return nil, fmt.Errorf("%w: the port %s", port.ErrForbidden, p)
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		addrs, err = c.opts.Resolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", port.ErrNetwork, err)
		}
	}
	var refused []string
	var lastErr error
	for _, a := range addrs {
		if !c.allowed(a) {
			refused = append(refused, a.String())
			continue
		}
		d := net.Dialer{Timeout: dialTimeout, ControlContext: c.control}
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), c.opts.DialPort))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, fmt.Errorf("%w: %w", port.ErrNetwork, lastErr)
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("%w: %s resolves to %s", port.ErrForbidden, host, strings.Join(refused, ", "))
	}
	return nil, fmt.Errorf("%w: %s has no address", port.ErrNetwork, host)
}

// control checks the address once more as the socket connects.
func (c *Client) control(_ context.Context, _, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", port.ErrForbidden, address)
	}
	if !c.allowed(ap.Addr()) {
		return fmt.Errorf("%w: %s", port.ErrForbidden, ap.Addr())
	}
	return nil
}

func (c *Client) allowed(a netip.Addr) bool { return c.opts.AllowPrivate || c.opts.Public(a) }

// Do sends a request.
func (c *Client) Do(ctx context.Context, r port.Request) (*port.Response, error) {
	if err := checkURL(r.URL); err != nil {
		return nil, err
	}
	timeout, maxBody := deliverTimeout, int64(deliverMaxBody)
	if r.Purpose == port.Fetch {
		timeout, maxBody = fetchTimeout, fetchMaxBody
		release, err := c.acquire(ctx, strings.ToLower(r.URL.Hostname()))
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if r.MaxBody > 0 {
		maxBody = r.MaxBody
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var body io.Reader
	if r.Body != nil {
		body = strings.NewReader(string(r.Body))
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL.String(), body)
	if err != nil {
		return nil, err
	}
	for k, vs := range r.Header {
		req.Header[k] = vs
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, classify(err)
	}
	defer func() { _ = res.Body.Close() }()
	// The transport decompresses gzip itself, so the limit is on what the body expands to (ADR-0012 §5).
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, classify(err)
	}
	if int64(len(b)) > maxBody {
		if r.Purpose == port.Deliver {
			// The status is the answer; the body is only for the operator's eyes.
			b = b[:maxBody]
		} else {
			return nil, fmt.Errorf("%w: more than %d bytes", port.ErrTooLarge, maxBody)
		}
	}
	return &port.Response{Status: res.StatusCode, Header: res.Header, Body: b, URL: res.Request.URL}, nil
}

func classify(err error) error {
	switch {
	case errors.Is(err, port.ErrForbidden), errors.Is(err, port.ErrRedirects), errors.Is(err, port.ErrNetwork):
		return err
	case strings.Contains(err.Error(), "server response headers exceeded"):
		return fmt.Errorf("%w: %w", port.ErrTooLarge, err)
	}
	return fmt.Errorf("%w: %w", port.ErrNetwork, err)
}

// acquire takes a slot of the fetches at a time, overall and for the host.
func (c *Client) acquire(ctx context.Context, host string) (func(), error) {
	c.mu.Lock()
	h := c.hosts[host]
	if h == nil {
		h = &hostSlots{slots: make(chan struct{}, fetchesPerHost)}
		c.hosts[host] = h
	}
	h.users++
	c.mu.Unlock()
	leave := func() {
		c.mu.Lock()
		if h.users--; h.users == 0 {
			delete(c.hosts, host)
		}
		c.mu.Unlock()
	}
	select {
	case h.slots <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, fmt.Errorf("%w: %w", port.ErrBusy, ctx.Err())
	}
	select {
	case c.global <- struct{}{}:
	case <-ctx.Done():
		<-h.slots
		leave()
		return nil, fmt.Errorf("%w: %w", port.ErrBusy, ctx.Err())
	}
	return func() {
		<-c.global
		<-h.slots
		leave()
	}, nil
}
