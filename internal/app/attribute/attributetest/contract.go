// SPDX-License-Identifier: AGPL-3.0-only

// Package attributetest checks a store of the history of the posts' attributes, and the filler on it.
package attributetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/attribute"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// Env is a new database: the store, the log, and what moves back every time that it holds, as if the duration had
// passed.
type Env struct {
	Store  attribute.Store
	Log    recordlog.Log
	Rewind func(by time.Duration)
}

// Store checks the store.
func Store(t *testing.T, env func(t *testing.T) Env) {
	t.Run("claims", func(t *testing.T) { t.Parallel(); claims(t, env(t)) })
	t.Run("history", func(t *testing.T) { t.Parallel(); history(t, env(t)) })
	t.Run("filler", func(t *testing.T) { t.Parallel(); filler(t, env(t)) })
}

func claims(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	if f, err := s.Filled(ctx); err != nil || len(f) != 0 && f[0] != 0 {
		t.Fatal(f, err)
	}
	all := make([]int, kernel.Partitions)
	for p := range all {
		all[p] = p
	}
	a, err := s.Claim(ctx, all, 8, time.Minute)
	if err != nil || len(a) != 8 {
		t.Fatal(a, err)
	}
	b, err := s.Claim(ctx, all, kernel.Partitions, time.Minute)
	if err != nil || len(b) != kernel.Partitions-8 {
		t.Fatal(len(b), err)
	}
	if c, _ := s.Claim(ctx, all, 1, time.Minute); len(c) != 0 {
		t.Fatal("claimed twice", c)
	}
	first := a[0]
	got, err := s.Fill(ctx, first, 5, nil, time.Minute)
	if err != nil || got.Position != 5 {
		t.Fatal(got, err)
	}
	// A position never goes back.
	if got, err = s.Fill(ctx, got, 3, nil, time.Minute); err != nil || got.Position != 5 {
		t.Fatal(got, err)
	}
	if f, _ := s.Filled(ctx); f[first.Partition] != 5 {
		t.Fatal(f)
	}
	for _, c := range append(a[1:], b...) {
		if err := s.Release(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	// Once the hold ended, another takes the partition and the first claim is lost.
	e.Rewind(2 * time.Minute)
	again, err := s.Claim(ctx, all, kernel.Partitions, time.Minute)
	if err != nil || len(again) != kernel.Partitions {
		t.Fatal(len(again), err)
	}
	if _, err := s.Fill(ctx, got, 9, nil, time.Minute); !errors.Is(err, attribute.ErrLost) {
		t.Fatal(err)
	}
	i := slices.IndexFunc(again, func(c attribute.Claim) bool { return c.Partition == first.Partition })
	if again[i].Position != 5 {
		t.Fatal(again[i])
	}
}

func history(t *testing.T, e Env) {
	ctx := t.Context()
	s := e.Store
	cs, err := s.Claim(ctx, []int{3}, 1, time.Minute)
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	post := "https://a.example/n/1"
	entries := []attribute.Entry{
		{Object: post, Record: "r1", Received: now.Add(-2 * time.Minute), Known: true,
			Attrs: filter.NewAttributes([]string{"go", "リレー"}, []string{"ja"}), Expires: now.Add(time.Hour)},
		{Object: post, Record: "r2", Received: now.Add(-time.Minute), Known: true, Attrs: filter.NewAttributes(nil, nil),
			Expires: now.Add(time.Hour)},
		{Object: "https://b.example/n/1", Record: "r3", Received: now, Expires: now.Add(time.Hour)},
		{Object: "https://c.example/n/1", Record: "r4", Received: now, Known: true, Expires: now.Add(-time.Second)},
	}
	if _, err := s.Fill(ctx, cs[0], 4, entries, time.Minute); err != nil {
		t.Fatal(err)
	}
	h, err := s.History(ctx, []string{post, "https://b.example/n/1", "https://c.example/n/1", "https://d.example/n/1"})
	if err != nil {
		t.Fatal(err)
	}
	got := h[post]
	if len(got) != 2 || got[0].Record != "r1" || !got[0].Received.Equal(entries[0].Received) || !got[0].Known ||
		fmt.Sprint(got[0].Attrs) != fmt.Sprint(entries[0].Attrs) || got[1].Record != "r2" || len(got[1].Attrs.Tags) != 0 {
		t.Fatalf("%+v", got)
	}
	if b := h["https://b.example/n/1"]; len(b) != 1 || b[0].Known {
		t.Fatalf("%+v", b)
	}
	if len(h["https://c.example/n/1"]) != 0 || len(h["https://d.example/n/1"]) != 0 {
		t.Fatalf("%+v", h)
	}
	if h, err := s.History(ctx, nil); err != nil || len(h) != 0 {
		t.Fatal(h, err)
	}
	if n, err := s.Trim(ctx, 10); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, _ := s.Trim(ctx, 10); n != 0 {
		t.Fatal(n)
	}
}

// fetcher serves posts, counts the fetches, and fails for the posts of down.example.
type fetcher struct {
	mu      sync.Mutex
	fetched map[string]int
}

func (f *fetcher) fetch(_ context.Context, uri string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fetched == nil {
		f.fetched = map[string]int{}
	}
	f.fetched[uri]++
	if uri == "https://down.example/n/1" {
		return nil, errors.New("connection refused")
	}
	return fmt.Appendf(nil, `{"id":%q,"type":"Note","tag":[{"type":"Hashtag","name":"#fetched"}],"contentMap":{"de":"x"}}`, uri), nil
}

func (f *fetcher) count(uri string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetched[uri]
}

func filler(t *testing.T, e Env) {
	ctx := t.Context()
	author := "https://a.example/u/1"
	n := 0
	rec := func(kind kernel.Kind, object string, body string) kernel.Record {
		n++
		return kernel.Record{ID: fmt.Sprintf("0190a000-0000-7000-8000-%012d", n), Partition: kernel.PartitionOf(author), Kind: kind,
			Activity: "https://a.example/a/" + string(kind) + object, Actor: author, Object: object, Sender: "a.example",
			Body: []byte(body)}
	}
	carried := `{"id":"https://a.example/a/1","type":"Create","actor":"https://a.example/u/1","object":{"id":"https://a.example/n/1",
		"type":"Note","tag":[{"type":"Hashtag","name":"#Go"}],"contentMap":{"en":"hi"}}}`
	records := []kernel.Record{
		rec(kernel.Create, "https://a.example/n/1", carried),
		rec(kernel.Boost, "https://b.example/n/1", `{}`),
		rec(kernel.Boost, "https://a.example/n/1", `{}`),                                  // known from the Create: not fetched
		rec(kernel.Create, "https://a.example/n/2", `{"object":"https://a.example/n/2"}`), // a URI only
		rec(kernel.ServerBoost, "https://down.example/n/1", `{}`),
		rec(kernel.Like, "https://b.example/n/1", `{}`),
		rec(kernel.Delete, "https://a.example/n/3", `{}`),
	}
	if _, err := e.Log.Append(ctx, records); err != nil {
		t.Fatal(err)
	}
	inUse := false
	fe := &fetcher{}
	filled := 0
	f := &attribute.Filler{Store: e.Store, Log: e.Log, Fetch: fe.fetch,
		InUse:     func(context.Context) (bool, error) { return inUse, nil },
		Retention: func(context.Context) (time.Duration, error) { return time.Hour, nil },
		Filled:    func() { filled++ },
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	p := kernel.PartitionOf(author)
	fill := func() {
		t.Helper()
		for {
			moved, err := f.Once(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !moved {
				return
			}
		}
	}
	// Without a condition, only what the records carry is read, and nothing is fetched.
	fill()
	if pos, _ := e.Store.Filled(ctx); pos[p] != int64(len(records)) || filled == 0 {
		t.Fatal(pos[p], filled)
	}
	h, _ := e.Store.History(ctx, []string{"https://a.example/n/1", "https://b.example/n/1", "https://a.example/n/2"})
	if len(h["https://a.example/n/1"]) != 1 || h["https://a.example/n/1"][0].Attrs.Tags[0] != "go" ||
		len(h["https://b.example/n/1"]) != 0 || len(h["https://a.example/n/2"]) != 0 || fe.count("https://b.example/n/1") != 0 {
		t.Fatalf("%+v", h)
	}
	// With one, a post that is only a URI is fetched once, for everyone; one that fails is not known.
	inUse = true
	more := []kernel.Record{
		rec(kernel.Boost, "https://c.example/n/1", `{}`),
		rec(kernel.Create, "https://a.example/n/4", `{"object":"https://a.example/n/4"}`),
		rec(kernel.ServerBoost, "https://down.example/n/1", `{}`),
		rec(kernel.Like, "https://c.example/n/1", `{}`),
	}
	if _, err := e.Log.Append(ctx, more); err != nil {
		t.Fatal(err)
	}
	fill()
	h, _ = e.Store.History(ctx, []string{"https://c.example/n/1", "https://a.example/n/4", "https://down.example/n/1"})
	if c := h["https://c.example/n/1"]; len(c) != 1 || !c[0].Known || c[0].Attrs.Tags[0] != "fetched" || c[0].Attrs.Langs[0] != "de" {
		t.Fatalf("%+v", c)
	}
	if a := h["https://a.example/n/4"]; len(a) != 1 || !a[0].Known {
		t.Fatalf("%+v", a)
	}
	if d := h["https://down.example/n/1"]; len(d) != 1 || d[0].Known || d[0].Record != more[2].ID {
		t.Fatalf("%+v", d)
	}
	if fe.count("https://c.example/n/1") != 1 || fe.count("https://down.example/n/1") != 1 {
		t.Fatal(fe.fetched)
	}
	// Records that left the log before they were filled are passed over.
	tail, _ := e.Log.Tail(ctx, p)
	gone := []kernel.Record{rec(kernel.Delete, "https://a.example/n/5", `{}`), rec(kernel.Delete, "https://a.example/n/6", `{}`)}
	if _, err := e.Log.Append(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Log.Trim(ctx, p, tail+2); err != nil {
		t.Fatal(err)
	}
	fill()
	if pos, _ := e.Store.Filled(ctx); pos[p] != tail+2 {
		t.Fatal(pos[p], tail)
	}
	// The expired entries go.
	e.Rewind(2 * time.Hour)
	if err := f.Trim(ctx); err != nil {
		t.Fatal(err)
	}
	if h, _ := e.Store.History(ctx, []string{"https://a.example/n/1"}); len(h["https://a.example/n/1"]) != 0 {
		t.Fatal(h)
	}
}
