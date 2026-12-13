// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mycroblog/relay/internal/adapter/db/postgres/loggen"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// int4 is n as an integer column takes it; a partition or a limit never exceeds it, and a larger n is clamped.
func int4(n int) int32 { return int32(min(max(n, math.MinInt32), math.MaxInt32)) } //nolint:gosec // clamped

// Log is the log in the database (ADR-0002 §4).
type Log struct{ db *DB }

var _ recordlog.Log = Log{}

// Log returns the log in the database.
func (d *DB) Log() Log { return Log{d} }

func (l Log) q() *loggen.Queries { return loggen.New(l.db.Pool) }

// Append implements recordlog.Log. The partitions are advanced in their order, so that two appends do not wait for
// each other's rows.
func (l Log) Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	out := slices.Clone(records)
	order := make([]int, len(out))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(out[a].Partition, out[b].Partition) })
	err := pgx.BeginFunc(ctx, l.db.Pool, func(tx pgx.Tx) error {
		q := loggen.New(tx)
		for start := 0; start < len(order); {
			p := out[order[start]].Partition
			end, bytes := start, int64(0)
			for end < len(order) && out[order[end]].Partition == p {
				bytes += out[order[end]].Size()
				end++
			}
			last, err := q.AdvancePartition(ctx, loggen.AdvancePartitionParams{Partition: int4(p), Count: int64(end - start), Bytes: bytes})
			if err != nil {
				return err
			}
			pos := last - int64(end-start)
			for _, i := range order[start:end] {
				pos++
				r := &out[i]
				id, err := uuid.Parse(r.ID)
				if err != nil {
					return err
				}
				r.Position = pos
				r.Received, err = q.InsertRecord(ctx, loggen.InsertRecordParams{
					Partition: int4(p), Position: pos, ID: pgtype.UUID{Bytes: id, Valid: true}, Kind: string(r.Kind),
					Activity: r.Activity, Actor: r.Actor, Object: r.Object, Sender: r.Sender, Visibility: string(r.Visibility), CreateActivity: r.Create,
					Relayed: r.Relayed, LdSignature: string(r.Signatures.LD), Proof: string(r.Signatures.Proof), Body: r.Body, Size: r.Size(),
				})
				if err != nil {
					return err
				}
				r.Received = r.Received.UTC()
			}
			start = end
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Read implements recordlog.Log.
func (l Log) Read(ctx context.Context, partition int, after int64, limit int) ([]kernel.Record, error) {
	rows, err := l.q().ReadRecords(ctx, loggen.ReadRecordsParams{Partition: int4(partition), After: after, Max: int4(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]kernel.Record, len(rows))
	for i, r := range rows {
		out[i] = kernel.Record{
			ID: uuid.UUID(r.ID.Bytes).String(), Partition: int(r.Partition), Position: r.Position, Kind: kernel.Kind(r.Kind),
			Activity: r.Activity, Actor: r.Actor, Object: r.Object, Sender: r.Sender, Visibility: kernel.Visibility(r.Visibility), Create: r.CreateActivity,
			Relayed: r.Relayed, Signatures: kernel.Signatures{LD: kernel.Verdict(r.LdSignature), Proof: kernel.Verdict(r.Proof)},
			Body: r.Body, Received: r.ReceivedAt.UTC(),
		}
	}
	return out, nil
}

// Tail implements recordlog.Log.
func (l Log) Tail(ctx context.Context, partition int) (int64, error) {
	t, err := l.q().Tail(ctx, int4(partition))
	if err != nil || len(t) == 0 {
		return 0, err
	}
	return t[0], nil
}

// Tails implements recordlog.Log.
func (l Log) Tails(ctx context.Context) (map[int]int64, error) {
	rows, err := l.q().Tails(ctx)
	out := make(map[int]int64, len(rows))
	for _, r := range rows {
		out[int(r.Partition)] = r.LastPosition
	}
	return out, err
}

// Before implements recordlog.Log.
func (l Log) Before(ctx context.Context, partition int, at time.Time) (int64, error) {
	return l.q().Before(ctx, loggen.BeforeParams{Partition: int4(partition), At: at})
}

// Expired implements recordlog.Log.
func (l Log) Expired(ctx context.Context, partition int, age time.Duration) (int64, error) {
	return l.q().Expired(ctx, loggen.ExpiredParams{Partition: int4(partition), AgeSeconds: age.Seconds()})
}

// Trim implements recordlog.Log.
func (l Log) Trim(ctx context.Context, partition int, through int64) (int, error) {
	var n int64
	err := pgx.BeginFunc(ctx, l.db.Pool, func(tx pgx.Tx) error {
		q := loggen.New(tx)
		r, err := q.TrimRecords(ctx, loggen.TrimRecordsParams{Partition: int4(partition), Through: through})
		if err != nil {
			return err
		}
		n = r.Records
		if r.Records == 0 {
			return nil
		}
		return q.ShrinkPartition(ctx, loggen.ShrinkPartitionParams{Partition: int4(partition), Bytes: r.Bytes})
	})
	return int(n), err
}

// Size implements recordlog.Log.
func (l Log) Size(ctx context.Context) (int64, error) { return l.q().Size(ctx) }
