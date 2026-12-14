// SPDX-License-Identifier: AGPL-3.0-only

package attribute

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// The pace of the filler. Provisional until phase 9.
const (
	// FetchTimeout bounds the fetch of one post.
	FetchTimeout = 30 * time.Second
	// Fetches is how many posts one claim fetches at a time; the claim is kept between them.
	Fetches = 8
	// ClaimHold is how long a claim holds: longer than one turn of fetches.
	ClaimHold = 2 * time.Minute
	// Claims is how many partitions one filler takes at a time.
	Claims = 8
	// FillBatch is how many records of a partition one read takes.
	FillBatch = 64
	// FillIdle is how long the filler waits when there is nothing to fill, unless woken.
	FillIdle = 2 * time.Second
	// TrimBatch is how many expired entries one trim removes.
	TrimBatch = 1000
)

// Filler reads the attributes of the posts of the log after it is appended, partition by partition, and keeps
// them in the history (ADR-0008 §4). A post carried whole is read from the record; a post that is only a URI is
// fetched once, for everyone, and only while a condition is in use.
type Filler struct {
	Store Store
	Log   recordlog.Log
	// Fetch gets a document signed with the relay's key.
	Fetch func(ctx context.Context, uri string) ([]byte, error)
	// InUse tells whether the relay or any participant has a condition.
	InUse func(ctx context.Context) (bool, error)
	// Retention is how long the history keeps an entry.
	Retention func(ctx context.Context) (time.Duration, error)
	// Filled is called after a partition was filled further: the groups that wait for it may go on.
	Filled func()
	Logger *slog.Logger
}

// Run fills until ctx ends. woken tells it that records were taken.
func (f *Filler) Run(ctx context.Context, woken <-chan struct{}) {
	for {
		moved, err := f.Once(ctx)
		if err != nil && ctx.Err() == nil {
			f.Logger.ErrorContext(ctx, "filling the attributes of posts", "error", err)
		}
		if moved {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-woken:
		case <-time.After(FillIdle):
		}
	}
}

// Once fills the partitions that it claims as far as the log goes, and reports whether it filled anything.
func (f *Filler) Once(ctx context.Context) (bool, error) {
	tails, err := f.Log.Tails(ctx)
	if err != nil {
		return false, err
	}
	filled, err := f.Store.Filled(ctx)
	if err != nil {
		return false, err
	}
	var behind []int
	for p, tail := range tails {
		if tail > filled[p] {
			behind = append(behind, p)
		}
	}
	if len(behind) == 0 {
		return false, nil
	}
	claims, err := f.Store.Claim(ctx, behind, Claims, ClaimHold)
	if err != nil || len(claims) == 0 {
		return false, err
	}
	inUse, err := f.InUse(ctx)
	if err != nil {
		return false, errors.Join(err, f.release(ctx, claims))
	}
	keep, err := f.Retention(ctx)
	if err != nil {
		return false, errors.Join(err, f.release(ctx, claims))
	}
	moved := false
	var errs []error
	for _, c := range claims {
		m, err := f.partition(ctx, c, inUse, keep)
		moved = moved || m
		errs = append(errs, err)
	}
	return moved, errors.Join(errors.Join(errs...), f.release(ctx, claims))
}

func (f *Filler) release(ctx context.Context, claims []Claim) error {
	var errs []error
	for _, c := range claims {
		if err := f.Store.Release(context.WithoutCancel(ctx), c); err != nil && !errors.Is(err, ErrLost) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// partition fills one claimed partition up to the tail of the log.
func (f *Filler) partition(ctx context.Context, c Claim, inUse bool, keep time.Duration) (bool, error) {
	moved := false
	for {
		recs, err := f.Log.Read(ctx, c.Partition, c.Position, FillBatch)
		if err != nil {
			return moved, err
		}
		if len(recs) == 0 {
			tail, err := f.Log.Tail(ctx, c.Partition)
			if err != nil || tail <= c.Position {
				return moved, err
			}
			// Records that left the log before they were filled.
			if c, err = f.Store.Fill(ctx, c, tail, nil, ClaimHold); err != nil {
				return moved, err
			}
			moved = true
			continue
		}
		for start := 0; start < len(recs); {
			entries, end, err := f.turn(ctx, recs[start:], inUse, keep)
			if err != nil {
				return moved, err
			}
			if c, err = f.Store.Fill(ctx, c, recs[start+end-1].Position, entries, ClaimHold); err != nil {
				return moved, err
			}
			moved = true
			if f.Filled != nil {
				f.Filled()
			}
			start += end
		}
	}
}

// turn reads the records from the first, up to Fetches fetches, and returns their entries and how many records
// it read.
func (f *Filler) turn(ctx context.Context, recs []kernel.Record, inUse bool, keep time.Duration) ([]Entry, int, error) {
	var entries []Entry
	type fetch struct {
		uri string
		at  int // in entries
	}
	var fetches []fetch
	known := map[string]bool{} // what the history knows of the posts of this turn
	n := 0
	for ; n < len(recs) && len(fetches) < Fetches; n++ {
		r := recs[n]
		e := Entry{Object: r.Object, Record: r.ID, Received: r.Received, Expires: r.Received.Add(keep)}
		switch r.Kind {
		case kernel.Create, kernel.Update:
			if a, ok := intake.Carried(r.Body); ok {
				e.Known, e.Attrs = true, a
				entries = append(entries, e)
				known[r.Object] = true
				continue
			}
		case kernel.Boost, kernel.ServerBoost:
		default:
			continue
		}
		if !inUse {
			continue // nothing reads it: no fetch (FR-234)
		}
		if r.Kind == kernel.Boost || r.Kind == kernel.ServerBoost {
			if known[r.Object] {
				continue
			}
			h, err := f.Store.History(ctx, []string{r.Object})
			if err != nil {
				return nil, 0, err
			}
			if knows(h[r.Object]) {
				known[r.Object] = true
				continue
			}
		}
		fetches = append(fetches, fetch{uri: r.Object, at: len(entries)})
		entries = append(entries, e)
		known[r.Object] = true
	}
	var wg sync.WaitGroup
	for _, ft := range fetches {
		wg.Go(func() {
			fctx, cancel := context.WithTimeout(ctx, FetchTimeout)
			defer cancel()
			doc, err := f.Fetch(fctx, ft.uri)
			if err != nil {
				f.Logger.InfoContext(ctx, "the post could not be fetched: its attributes are not known", "uri", ft.uri, "error", err)
				return
			}
			a, ok := intake.Fetched(doc, ft.uri)
			if !ok {
				f.Logger.InfoContext(ctx, "the fetched document is not the post: its attributes are not known", "uri", ft.uri)
				return
			}
			entries[ft.at].Known, entries[ft.at].Attrs = true, a
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	return entries, n, nil
}

func knows(h []Entry) bool {
	for _, e := range h {
		if e.Known {
			return true
		}
	}
	return false
}

// Trim removes the expired entries of the history.
func (f *Filler) Trim(ctx context.Context) error {
	for {
		n, err := f.Store.Trim(ctx, TrimBatch)
		if err != nil || n < TrimBatch {
			return err
		}
	}
}
