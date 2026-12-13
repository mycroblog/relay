// SPDX-License-Identifier: AGPL-3.0-only

package outbound_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/outbound"
	port "github.com/mycroblog/relay/internal/app/outbound"
)

func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.215.14":         true,
		"2606:2800:21f:cb07::1": true,
		"64:ff9b::5db8:d70e":    true, // NAT64 of a public address
		"2002:5db8:d70e::1":     true, // 6to4 of a public address
		"10.0.0.1":              false,
		"172.16.0.1":            false,
		"192.168.1.1":           false,
		"127.0.0.1":             false,
		"169.254.169.254":       false, // the metadata of AWS, Google Cloud and Azure
		"100.100.100.200":       false, // Alibaba Cloud's metadata
		"0.0.0.0":               false,
		"255.255.255.255":       false,
		"224.0.0.1":             false,
		"198.18.0.1":            false,
		"::1":                   false,
		"::":                    false,
		"fe80::1":               false,
		"fd00:ec2::254":         false, // AWS's IPv6 metadata
		"::ffff:127.0.0.1":      false,
		"::ffff:10.0.0.1":       false,
		"64:ff9b::a00:1":        false, // NAT64 of 10.0.0.1
		"64:ff9b:1::1":          false,
		"2002:a00:1::1":         false, // 6to4 of 10.0.0.1
		"2001:db8::1":           false,
		"2001::1":               false, // Teredo
	} {
		if got := outbound.Public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

// names resolves the test names; every one of them is the test server on the loopback address.
type names map[string]string

func (n names) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	a, ok := n[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return []netip.Addr{netip.MustParseAddr(a)}, nil
}

type fixture struct {
	srv    *httptest.Server
	client *outbound.Client
}

// setup starts a TLS server on 127.0.0.1 and a client that takes 127.0.0.1 alone as public, so that the checks
// are those of production: ok.example.com and other.example.com lead to the server, internal.example.com to 127.0.0.2.
func setup(t *testing.T, h http.Handler) fixture {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	c := outbound.New(outbound.Options{
		UserAgent: "relay-test",
		Resolver:  names{"ok.example.com": "127.0.0.1", "other.example.com": "127.0.0.1", "internal.example.com": "127.0.0.2"},
		Public:    func(a netip.Addr) bool { return a == netip.MustParseAddr("127.0.0.1") },
		DialPort:  p,
		RootCAs:   pool,
	})
	t.Cleanup(c.Close)
	return fixture{srv, c}
}

func get(t *testing.T, c *outbound.Client, raw string) (*port.Response, error) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(t.Context(), port.Request{Purpose: port.Fetch, Method: http.MethodGet, URL: u})
}

func TestURLs(t *testing.T) {
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			http.Error(w, "not HTTP/2", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(r.Header.Get("User-Agent")))
	}))
	res, err := get(t, f.client, "https://ok.example.com/actor")
	if err != nil || res.Status != http.StatusOK || string(res.Body) != "relay-test" {
		t.Fatalf("%v %+v", err, res)
	}
	for _, bad := range []string{
		"http://ok.example.com/actor",
		"https://ok.example.com:8443/actor",
		"https://user:pass@ok.example.com/actor",
		"https://internal.example.com/actor",
		"https://127.0.0.2/actor",
	} {
		if _, err := get(t, f.client, bad); !errors.Is(err, port.ErrForbidden) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := get(t, f.client, "https://ok.example.com:443/actor"); err != nil {
		t.Errorf("an explicit 443: %v", err)
	}
	if _, err := get(t, f.client, "https://unknown.example.com/actor"); !errors.Is(err, port.ErrNetwork) {
		t.Errorf("an unknown name: %v", err)
	}
}

func TestRedirects(t *testing.T) {
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-other":
			http.Redirect(w, r, "https://other.example.com/final", http.StatusFound)
		case "/to-internal":
			http.Redirect(w, r, "https://internal.example.com/final", http.StatusFound)
		case "/to-http":
			http.Redirect(w, r, "http://other.example.com/final", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		default:
			_, _ = w.Write([]byte("final"))
		}
	}))
	res, err := get(t, f.client, "https://ok.example.com/to-other")
	if err != nil || string(res.Body) != "final" || res.URL.Host != "other.example.com" {
		t.Errorf("followed: %v %+v", err, res)
	}
	for path, want := range map[string]error{"/to-internal": port.ErrForbidden, "/to-http": port.ErrForbidden, "/loop": port.ErrRedirects} {
		if _, err := get(t, f.client, "https://ok.example.com"+path); !errors.Is(err, want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	u, _ := url.Parse("https://ok.example.com/to-other")
	res, err = f.client.Do(t.Context(), port.Request{Purpose: port.Deliver, Method: http.MethodPost, URL: u, Body: []byte("{}")})
	if err != nil || res.Status != http.StatusFound {
		t.Errorf("a POST is not followed: %v %+v", err, res)
	}
}

func TestLimits(t *testing.T) {
	big := bytes.Repeat([]byte("a"), 2<<20)
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			_, _ = w.Write(big)
		case "/gzip":
			// 2 MiB that compresses to a few kilobytes.
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			_, _ = z.Write(big)
			_ = z.Close()
		case "/header":
			w.Header().Set("X-Big", strings.Repeat("a", 100<<10))
		}
	}))
	for _, path := range []string{"/big", "/gzip"} {
		if _, err := get(t, f.client, "https://ok.example.com"+path); !errors.Is(err, port.ErrTooLarge) {
			t.Errorf("%s: %v", path, err)
		}
	}
	// Over HTTP/2 a header beyond the limit breaks the connection, which reads as a failure of the network.
	if _, err := get(t, f.client, "https://ok.example.com/header"); !errors.Is(err, port.ErrTooLarge) && !errors.Is(err, port.ErrNetwork) {
		t.Errorf("/header: %v", err)
	}
	u, _ := url.Parse("https://ok.example.com/big")
	res, err := f.client.Do(t.Context(), port.Request{Purpose: port.Deliver, Method: http.MethodPost, URL: u, Body: []byte("{}")})
	if err != nil || res.Status != http.StatusOK || len(res.Body) != 4<<10 {
		t.Errorf("a delivery keeps its status: %v", err)
	}
}

func TestFetchesPerHost(t *testing.T) {
	var running, most atomic.Int32
	release := make(chan struct{})
	f := setup(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := running.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		<-release
		running.Add(-1)
	}))
	done := make(chan error, 6)
	for range 6 {
		go func() { _, err := get(t, f.client, "https://ok.example.com/slow"); done <- err }()
	}
	time.Sleep(300 * time.Millisecond)
	if got := running.Load(); got != 4 {
		t.Errorf("%d fetches at a time to one host, want 4", got)
	}
	// One more, with a short deadline: it waits for a slot and gives up.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	u, _ := url.Parse("https://ok.example.com/slow")
	if _, err := f.client.Do(ctx, port.Request{Purpose: port.Fetch, Method: http.MethodGet, URL: u}); !errors.Is(err, port.ErrBusy) {
		t.Errorf("waiting: %v", err)
	}
	close(release)
	for range 6 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if most.Load() != 4 {
		t.Errorf("at most %d at a time", most.Load())
	}
}
