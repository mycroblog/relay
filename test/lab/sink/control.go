// SPDX-License-Identifier: AGPL-3.0-only

package sink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// Load is what the senders send.
type Load struct {
	// Relay is the relay's host, and Targets the addresses of its processes: a request goes to the next of them, and
	// to another when one does not answer.
	Relay   string   `json:"relay"`
	Targets []string `json:"targets"`
	Servers int      `json:"servers"` // the sending servers
	Authors int      `json:"authors"` // the authors, over the servers; each sends one record after another
	// Rate is the records a second over all authors; 0 for as fast as they are taken.
	Rate float64 `json:"rate"`
	// Records ends the load after so many, and Seconds after so long.
	Records int `json:"records"`
	Seconds int `json:"seconds"`
	// Edits makes one record in so many an edit of the one before, and Deletes a deletion.
	Edits   int `json:"edits"`
	Deletes int `json:"deletes"`
	// Size is the length of the text of a post.
	Size int `json:"size"`
}

// Report is what came of it.
type Report struct {
	Sent     int64     `json:"sent"`  // records answered with 202
	Tries    int64     `json:"tries"` // requests to send them
	Requests int64     `json:"requests"`
	Taken    int64     `json:"taken"`
	Well     int64     `json:"well"` // of Taken, by receivers that behave
	Twice    int64     `json:"twice"`
	Sending  bool      `json:"sending"`
	Latency  []float64 `json:"latency"` // of the receivers that behave: p50, p90, p99, p99.9 and the last, in milliseconds
	// Receivers tells of each, when the order is kept: what did not come, and what came out of order.
	Receivers map[string]ReceiverReport `json:"receivers,omitempty"`
}

// ReceiverReport is what came to one receiver.
type ReceiverReport struct {
	Taken   int64     `json:"taken"`
	Twice   int64     `json:"twice"`
	Missing int64     `json:"missing"`
	Wrong   []Swap    `json:"wrong,omitempty"` // records that came before an earlier one of their author
	Latency []float64 `json:"latency"`
}

// Swap is a record that came after a later one of its author.
type Swap struct {
	Author string `json:"author"`
	Late   int32  `json:"late"`
	Early  int32  `json:"early"`
}

func (w Swap) String() string { return fmt.Sprintf("%s: %d came after %d", w.Author, w.Late, w.Early) }

// Activity is the id of an author's record.
func Activity(author string, n int) string {
	return "https://" + author + "/act/" + strconv.Itoa(n)
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Sink) control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("POST /reset", func(w http.ResponseWriter, _ *http.Request) { s.reset(); w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("POST /latency/reset", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.latency.reset()
		for _, a := range s.arrivals {
			a.latency.reset()
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /behavior", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]Behavior
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		for host, v := range b {
			s.behavior[host] = v
		}
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /cut/{port}/{cut}", func(w http.ResponseWriter, r *http.Request) {
		p := s.proxies[r.PathValue("port")]
		if p == nil {
			http.NotFound(w, r)
			return
		}
		p.set(r.PathValue("cut") == "true")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, r *http.Request) {
		var l Load
		if err := json.NewDecoder(r.Body).Decode(&l); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !s.flying.CompareAndSwap(0, 1) {
			http.Error(w, "sending already", http.StatusConflict)
			return
		}
		go func() { defer s.flying.Store(0); s.send(context.WithoutCancel(r.Context()), l) }()
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /report", func(w http.ResponseWriter, r *http.Request) { answer(w, s.report(r.URL.Query()["receiver"])) })
	return mux
}

// send has the authors send until the load ends. A record is sent until it is taken: the authors' next ones wait for
// it, as the order that the relay took them in is the order of their numbers.
func (s *Sink) send(ctx context.Context, l Load) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pace := make(chan struct{}, 1024)
	go func() {
		defer close(pace)
		start := time.Now()
		for n := 0; l.Records == 0 || n < l.Records; n++ {
			if l.Rate > 0 {
				if d := time.Until(start.Add(time.Duration(float64(n) / l.Rate * float64(time.Second)))); d > 0 {
					time.Sleep(d)
				}
			}
			if l.Seconds > 0 && time.Since(start) > time.Duration(l.Seconds)*time.Second {
				return
			}
			pace <- struct{}{}
		}
	}()
	var wg sync.WaitGroup
	for a := range l.Authors {
		wg.Go(func() {
			host := Sender(a%l.Servers + 1)
			author := host + "/u/" + strconv.Itoa(a)
			s.mu.Lock()
			next := len(s.when[author])
			s.mu.Unlock()
			for range pace {
				s.one(ctx, l, host, author, next)
				next++
			}
		})
	}
	wg.Wait()
}

func (s *Sink) one(ctx context.Context, l Load, host, author string, n int) {
	actor := "https://" + author
	post := func(n int) string { return actor + "/note/" + strconv.Itoa(n) }
	note := func(n int, text string) map[string]any {
		return map[string]any{"id": post(n), "type": "Note", "attributedTo": actor, "to": []string{"https://www.w3.org/ns/activitystreams#Public"}, "published": time.Now().UTC().Format(time.RFC3339),
			"content": text + string(bytes.Repeat([]byte("x"), l.Size))}
	}
	activity := map[string]any{"@context": "https://www.w3.org/ns/activitystreams", "id": Activity(author, n), "type": "Create", "actor": actor,
		"to": []string{"https://www.w3.org/ns/activitystreams#Public"}, "cc": []string{actor + "/followers"}, "object": note(n, "post ")}
	switch {
	case l.Edits > 0 && n%l.Edits == l.Edits-1:
		o := note(n-1, "edited ")
		o["updated"] = o["published"]
		activity["type"], activity["object"] = "Update", o
	case l.Deletes > 0 && n%l.Deletes == l.Deletes-1:
		activity["type"], activity["object"] = "Delete", map[string]any{"id": post(n - 1), "type": "Tombstone"}
	}
	body, err := json.Marshal(activity)
	if err != nil {
		panic(err)
	}
	for try := 0; ; try++ {
		target := l.Targets[(n+try)%len(l.Targets)]
		s.tries.Add(1)
		// Told before the answer, as a delivery may overtake it. A try that is lost moves it on.
		s.stamp(author, n)
		status, err := s.post(ctx, l.Relay, target, host, body)
		if err == nil && status == http.StatusAccepted {
			break
		}
		if err == nil && status < 500 {
			fmt.Printf("sink: the relay refused a record of %s for good: %d\n", author, status)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(min(50*(try+1), 1000)) * time.Millisecond):
		}
	}
	s.sent.Add(1)
	s.mu.Lock()
	s.accepted[author] = append(s.accepted[author], n)
	s.mu.Unlock()
}

func (s *Sink) stamp(author string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.when[author]
	for len(w) <= n {
		w = append(w, 0)
	}
	w[n] = time.Now().UnixMicro()
	s.when[author] = w
}

func (s *Sink) post(ctx context.Context, relay, target, host string, body []byte) (int, error) {
	u := &url.URL{Scheme: "https", Host: relay, Path: "/inbox"}
	h, err := signature.Sign(signature.Outgoing{Method: http.MethodPost, URL: u, Body: body, Now: time.Now()},
		signature.Signer{KeyID: "https://" + host + "/actor#main-key", Key: s.key}, signature.Cavage)
	if err != nil {
		return 0, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+target+"/inbox", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	r.Header = h
	r.Header.Set("Content-Type", "application/activity+json")
	r.Host = relay
	res, err := s.inner.Do(r)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res.StatusCode, nil
}

var shares = []float64{.5, .9, .99, .999, 1}

func (s *Sink) report(receivers []string) Report {
	r := Report{Sent: s.sent.Load(), Tries: s.tries.Load(), Requests: s.requests.Load(), Taken: s.taken.Load(), Well: s.well.Load(), Twice: s.twice.Load(), Sending: s.flying.Load() != 0}
	s.mu.Lock()
	r.Latency = s.latency.quantiles(shares...)
	accepted := make(map[string][]int, len(s.accepted))
	for a, ns := range s.accepted {
		accepted[a] = ns[:len(ns):len(ns)]
	}
	s.mu.Unlock()
	for _, host := range receivers {
		if r.Receivers == nil {
			r.Receivers = map[string]ReceiverReport{}
		}
		a, _ := s.receiver(host)
		a.mu.Lock()
		v := ReceiverReport{Taken: a.taken, Twice: a.twice, Latency: a.latency.quantiles(shares...)}
		for author, ns := range accepted {
			seen := a.seen[author]
			for _, n := range ns {
				if n/64 >= len(seen) || seen[n/64]&(1<<(n%64)) == 0 {
					v.Missing++
				}
			}
		}
		for author, order := range a.order {
			for i := 1; i < len(order); i++ {
				if order[i] < order[i-1] && len(v.Wrong) < 20 {
					v.Wrong = append(v.Wrong, Swap{author, order[i], order[i-1]})
				}
			}
		}
		a.mu.Unlock()
		r.Receivers[host] = v
	}
	return r
}
