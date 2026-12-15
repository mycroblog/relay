// SPDX-License-Identifier: AGPL-3.0-only

package recordlog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// An inlet is a broker that takes the records in place of the log, so that a burst does not reach the database
// (ADR-0002 §6). The intake appends to the broker, and the Ingester moves what the broker holds to the log.

// The ends of what an inlet keeps in the database. Provisional until phase 9.
const (
	// InletRetention is how long the broker holds a record that nobody takes from it.
	InletRetention = 14 * 24 * time.Hour
	// IngestedKeep is how long the log remembers the ids of the records that came through an inlet. One that the
	// broker gives again after that is appended again, and the receivers drop it by its id.
	IngestedKeep = 24 * time.Hour
)

// OrderOf is the unit of order of a record in a broker: its author, in a form that every broker takes.
func OrderOf(r kernel.Record) string {
	h := sha256.Sum256([]byte(r.Actor))
	return hex.EncodeToString(h[:16])
}

// Inbound is the side of the log in the database that an inlet needs.
type Inbound interface {
	// AppendOnce appends the records that it has not appended before, by their ids. A record that it has gets no
	// position.
	AppendOnce(ctx context.Context, records []kernel.Record) ([]kernel.Record, error)
	// Spill keeps the data of a record that is too large for the broker, until RemoveSpilled.
	Spill(ctx context.Context, id string, data []byte) error
	Spilled(ctx context.Context, id string) ([]byte, bool, error)
	RemoveSpilled(ctx context.Context, id string) error
	// ForgetInbound removes the ids and the spilled records that are older than the ages.
	ForgetInbound(ctx context.Context, ingested, spilled time.Duration) error
}

// Arrival is a record as it came out of the broker.
type Arrival struct {
	Data []byte    // what Encode wrote; empty when the record was spilled
	Ref  string    // the id of a spilled record
	Sent time.Time // when the broker took it
}

// Ingester moves records from an inlet to the log.
type Ingester struct {
	In Inbound
	// Took tells the delivery that the log has more.
	Took   func()
	Logger *slog.Logger

	batch *Batcher
	delay metric.Float64Histogram
}

type onceLog struct {
	Log
	in Inbound
}

func (o onceLog) Append(ctx context.Context, rs []kernel.Record) ([]kernel.Record, error) {
	return o.in.AppendOnce(ctx, rs)
}

// NewIngester returns an ingester that appends at most max records at once.
func NewIngester(in Inbound, took func(), max int, log *slog.Logger) (*Ingester, error) {
	h, err := otel.Meter("github.com/mycroblog/relay/internal/app/recordlog").Float64Histogram("relay.inlet.delay",
		metric.WithDescription("How long a record was in the inlet before it was in the log"), metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	return &Ingester{In: in, Took: took, Logger: log, batch: NewBatcher(onceLog{in: in}, max), delay: h}, nil
}

// Ingest appends what arrived, in its order. After a success the broker may forget it. The arrivals of one author
// must come one call after another, in their order.
func (g *Ingester) Ingest(ctx context.Context, as []Arrival) error {
	var records []kernel.Record
	var refs []string
	var sent []time.Time
	for _, a := range as {
		data := a.Data
		if a.Ref != "" {
			d, found, err := g.In.Spilled(ctx, a.Ref)
			if err != nil {
				return err
			}
			if !found {
				continue // appended before: the spilled record goes after that
			}
			data = d
			refs = append(refs, a.Ref)
		}
		r, err := Decode(data)
		if err != nil {
			// Asking for it again would give the same, and hold up what comes after it.
			g.Logger.ErrorContext(ctx, "the inlet gave what is not a record; it is dropped", "error", err, "bytes", len(data))
			continue
		}
		records = append(records, r)
		sent = append(sent, a.Sent)
	}
	if len(records) == 0 {
		return nil
	}
	out, err := g.batch.Append(ctx, records)
	if err != nil {
		return fmt.Errorf("moving records from the inlet to the log: %w", err)
	}
	for i, r := range out {
		if r.Position == 0 {
			continue
		}
		if !sent[i].IsZero() {
			g.delay.Record(ctx, max(time.Since(sent[i]).Seconds(), 0))
		}
		g.Logger.DebugContext(ctx, "inlet: taken into the log", "record", r.ID, "partition", r.Partition, "position", r.Position)
	}
	var errs []error
	for _, ref := range refs {
		errs = append(errs, g.In.RemoveSpilled(ctx, ref))
	}
	if err := errors.Join(errs...); err != nil {
		g.Logger.WarnContext(ctx, "a spilled record was not removed; it goes with its age", "error", err)
	}
	if g.Took != nil {
		g.Took()
	}
	return nil
}

// Sweep removes what the log keeps for the inlet past its use.
func (g *Ingester) Sweep(ctx context.Context) error {
	return g.In.ForgetInbound(ctx, IngestedKeep, InletRetention+IngestedKeep)
}
