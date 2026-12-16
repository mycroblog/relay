// SPDX-License-Identifier: AGPL-3.0-only

// Package sink plays every server around a relay in one process, for the tests of failures and of load (ADR-0010 §2,
// §5): the participants that receive, those that send, the names that lead to them, and the network between the
// relay and what it depends on, which it can cut.
package sink

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"hash/fnv"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Domain holds every server that the sink plays: receivers r<n> and senders s<n>.
const Domain = "lab.test"

// Receiver names a server that the relay delivers to.
func Receiver(n int) string { return "r" + strconv.Itoa(n) + "." + Domain }

// Sender names a server that sends to the relay.
func Sender(n int) string { return "s" + strconv.Itoa(n) + "." + Domain }

// Behavior is how a receiver answers.
type Behavior struct {
	// Delay is how long it takes over each record, in milliseconds.
	Delay int `json:"delay,omitempty"`
	// Far tells that it is well, and the delay is only that of the way to it.
	Far bool `json:"far,omitempty"`
	// Status is what it answers instead of taking a record; 0 to take it. Hang answers nothing.
	Status int  `json:"status,omitempty"`
	Hang   bool `json:"hang,omitempty"`
	// Every makes Status and Hang apply to one record in so many, chosen by the record; 0 for all.
	Every int `json:"every,omitempty"`
	// Flaky makes Status and Hang apply by chance, to one request in so many.
	Flaky int `json:"flaky,omitempty"`
}

// Sink is the servers. It keeps, per receiver, what each author's records were in the order that they first came.
type Sink struct {
	key   *rsa.PrivateKey
	ip    net.IP
	inner *http.Client // to the relay's processes
	// Keep tells whether the order of arrival is kept, which takes memory per delivery.
	keep bool

	mu       sync.Mutex
	behavior map[string]Behavior
	arrivals map[string]*arrivals // by receiver
	accepted map[string][]int     // by author, the numbers answered with 202, in order
	when     map[string][]int64   // by author and number, when it was accepted, in unix microseconds
	proxies  map[string]*proxy

	latency  *histogram
	requests atomic.Int64
	taken    atomic.Int64
	well     atomic.Int64
	twice    atomic.Int64
	sent     atomic.Int64
	tries    atomic.Int64
	flying   atomic.Int64
}

type arrivals struct {
	mu      sync.Mutex
	order   map[string][]int32 // by author
	seen    map[string][]uint64
	taken   int64
	twice   int64
	latency *histogram
}

// New makes a sink whose names lead to ip.
func New(ip net.IP, keep bool) (*Sink, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	s := &Sink{key: key, ip: ip, keep: keep, inner: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 1024, IdleConnTimeout: 90 * time.Second}},
		proxies: map[string]*proxy{}}
	s.reset()
	return s, nil
}

func (s *Sink) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.behavior = map[string]Behavior{}
	s.arrivals = map[string]*arrivals{}
	s.accepted = map[string][]int{}
	s.when = map[string][]int64{}
	s.latency = &histogram{}
	for _, c := range []*atomic.Int64{&s.requests, &s.taken, &s.well, &s.twice, &s.sent, &s.tries} {
		c.Store(0)
	}
}

func (s *Sink) receiver(host string) (*arrivals, Behavior) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.arrivals[host]
	if a == nil {
		a = &arrivals{order: map[string][]int32{}, seen: map[string][]uint64{}, latency: &histogram{}}
		s.arrivals[host] = a
	}
	return a, s.behavior[host]
}

// record reads what came: the author and the number of the record. The relay sends the original, whose id ends in
// the number, or announces the post, whose id does too.
func record(body []byte) (author string, n int, ok bool) {
	var a struct {
		Type   string          `json:"type"`
		ID     string          `json:"id"`
		Object json.RawMessage `json:"object"`
	}
	if json.Unmarshal(body, &a) != nil {
		return "", 0, false
	}
	id := a.ID
	if a.Type == "Announce" {
		if json.Unmarshal(a.Object, &id) != nil {
			return "", 0, false
		}
	}
	// https://s1.lab.test/u/3/act/17 and https://s1.lab.test/u/3/note/17
	parts := strings.Split(id, "/")
	if len(parts) != 7 || parts[3] != "u" {
		return "", 0, false
	}
	n, err := strconv.Atoi(parts[6])
	return strings.Join(parts[2:5], "/"), n, err == nil
}

// spread keeps the authors from all failing at the same number.
func spread(author string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(author))
	return int(h.Sum32() % 10007)
}

func (s *Sink) inbox(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	s.requests.Add(1)
	a, b := s.receiver(host)
	author, n, ok := record(body)
	hit := b.Status != 0 || b.Hang
	if hit && b.Every > 0 {
		hit = ok && (n+spread(author))%b.Every == b.Every-1
	}
	if hit && b.Flaky > 0 {
		hit = chance(b.Flaky)
	}
	if b.Delay > 0 {
		select {
		case <-time.After(time.Duration(b.Delay) * time.Millisecond):
		case <-r.Context().Done():
			return
		}
	}
	if hit && b.Hang {
		<-r.Context().Done()
		return
	}
	if hit {
		http.Error(w, "not now", b.Status)
		return
	}
	if ok {
		s.take(a, author, n, b.Far || b == (Behavior{}))
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Sink) take(a *arrivals, author string, n int, well bool) {
	now := time.Now().UnixMicro()
	var at int64
	s.mu.Lock()
	if w := s.when[author]; n < len(w) {
		at = w[n]
	}
	s.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := a.seen[author]
	for len(seen) <= n/64 {
		seen = append(seen, 0)
	}
	a.seen[author] = seen
	if seen[n/64]&(1<<(n%64)) != 0 {
		a.twice++
		s.twice.Add(1)
		return
	}
	seen[n/64] |= 1 << (n % 64)
	a.taken++
	s.taken.Add(1)
	if well {
		s.well.Add(1)
	}
	if s.keep {
		a.order[author] = append(a.order[author], int32(n)) //nolint:gosec // G115: far below
	}
	if at > 0 {
		d := time.Duration(max(now-at, 0)) * time.Microsecond
		if well {
			s.latency.add(d)
		}
		a.latency.add(d)
	}
}

// document serves the actors of the senders and the receivers, and nodeinfo.
func (s *Sink) document(w http.ResponseWriter, r *http.Request) {
	base := "https://" + r.Host
	w.Header().Set("Content-Type", "application/activity+json")
	var doc any
	switch {
	case r.URL.Path == "/actor" || strings.HasPrefix(r.URL.Path, "/u/"):
		der, err := x509.MarshalPKIXPublicKey(&s.key.PublicKey)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		id, kind := base+r.URL.Path, "Person"
		if r.URL.Path == "/actor" {
			kind = "Application"
		}
		doc = map[string]any{
			"@context": []string{"https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"}, "id": id, "type": kind,
			"preferredUsername": "lab", "inbox": base + "/inbox", "outbox": id + "/outbox", "endpoints": map[string]string{"sharedInbox": base + "/inbox"},
			"publicKey": map[string]string{"id": id + "#main-key", "owner": id, "publicKeyPem": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))},
		}
	case r.URL.Path == "/.well-known/nodeinfo":
		doc = map[string]any{"links": []any{map[string]string{"rel": "http://nodeinfo.diaspora.software/ns/schema/2.0", "href": base + "/nodeinfo/2.0"}}}
	case r.URL.Path == "/nodeinfo/2.0":
		doc = map[string]any{"version": "2.0", "software": map[string]string{"name": "lab", "version": "1"}}
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(doc)
}

// certificate makes a CA and a certificate for every name, and writes the CA to dir.
func certificate(dir string) (tls.Certificate, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "relay lab"}, NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "*." + Domain}, DNSNames: []string{"*." + Domain}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	err = os.WriteFile(filepath.Join(dir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644) //nolint:gosec // G306: for the relay's user
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, err
}

// Serve runs the sink until ctx ends: HTTPS on 443, DNS on 53, the control on 8080 and the proxies. dir gets the CA.
func (s *Sink) Serve(ctx context.Context, dir string, proxies map[string]string) error {
	cert, err := certificate(dir)
	if err != nil {
		return err
	}
	failed := make(chan error, 8)
	for listen, to := range proxies {
		p, err := newProxy(listen, to)
		if err != nil {
			return err
		}
		s.proxies[listen] = p
		go p.run()
	}
	go func() { failed <- s.names(ctx) }()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /inbox", s.inbox)
	mux.HandleFunc("GET /", s.document)
	quiet := log.New(io.Discard, "", 0) // the relays that are killed leave handshakes unfinished
	tlsSrv := &http.Server{Addr: ":443", Handler: mux, ErrorLog: quiet, ReadHeaderTimeout: time.Minute, IdleTimeout: 5 * time.Minute,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
	go func() { failed <- tlsSrv.ListenAndServeTLS("", "") }()
	control := &http.Server{Addr: ":8080", Handler: s.control(), ReadHeaderTimeout: time.Minute}
	go func() { failed <- control.ListenAndServe() }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
