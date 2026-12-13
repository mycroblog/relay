// SPDX-License-Identifier: AGPL-3.0-only

// Package outbound is the port of the one component that every request to another server goes through:
// deliveries, fetches of keys and posts, nodeinfo, and the checks of administrators (ADR-0012 §1).
package outbound

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Purpose is what a request is for. Fetches are bounded in number, overall and per host, apart from deliveries
// (ADR-0012 §7).
type Purpose int

// The purposes.
const (
	Fetch Purpose = iota
	Deliver
)

// Request is a request to another server.
type Request struct {
	Purpose Purpose
	Method  string
	URL     *url.URL
	Header  http.Header
	// Body is the body; nil for a request without one.
	Body []byte
	// MaxBody bounds the body of the response, measured after decompression (ADR-0012 §5). Zero takes the
	// default of the purpose.
	MaxBody int64
}

// Response is what came back. Its body is bounded and read in full.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
	// URL is where the response came from, after any redirects.
	URL *url.URL
}

// Client sends requests. It refuses what ADR-0012 refuses before anything is sent, and follows redirects of GET
// only.
type Client interface {
	Do(ctx context.Context, r Request) (*Response, error)
}

// The refusals and failures. They wrap the detail; callers branch with errors.Is.
var (
	// ErrForbidden: the URL or an address it resolves to may not be reached (ADR-0012 §2, §3).
	ErrForbidden = errors.New("the destination may not be reached")
	// ErrTooLarge: the response is beyond its limits (ADR-0012 §5).
	ErrTooLarge = errors.New("the response is too large")
	// ErrRedirects: too many redirects, or a redirect of a request that is not a GET.
	ErrRedirects = errors.New("redirected too often")
	// ErrBusy: the limit of fetches at a time was reached and the context ended while waiting.
	ErrBusy = errors.New("too many fetches at a time")
	// ErrNetwork: the request could not be completed: name resolution, connection, TLS, or time.
	ErrNetwork = errors.New("the request failed")
)

// RetryAfter returns how long the response asks to wait before another request: its Retry-After, in seconds or as
// a time, 0 when it has none.
func (r *Response) RetryAfter(now time.Time) time.Duration {
	v := r.Header.Get("Retry-After")
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(v); err == nil && s > 0 {
		return time.Duration(min(s, 365*24*3600)) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0)
	}
	return 0
}

// Snippet is a short, plain text piece of the response's body: shown to the operator as text, never as it came
// (ADR-0012 §6).
func (r *Response) Snippet() string {
	s := strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f {
			return ' '
		}
		return c
	}, string(r.Body))
	if rs := []rune(s); len(rs) > 200 {
		s = string(rs[:200]) + "…"
	}
	return s
}
