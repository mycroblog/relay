// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/loggen"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Log is the log in the database (ADR-0002 §4). SQLite has one writer, so positions commit in order.
type Log struct{ db *DB }

var (
	_ recordlog.Movable = Log{}
	_ recordlog.Inbound = Log{}
)

// Log returns the log in the database.
func (d *DB) Log() Log { return Log{d} }

func (l Log) q() *loggen.Queries { return loggen.New(l.db.Read) }

// Append implements recordlog.Log.
func (l Log) Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	out := slices.Clone(records)
	all := make([]int, len(out))
	for i := range all {
		all[i] = i
	}
	if err := l.write(ctx, func(q *loggen.Queries) error { return appendTo(ctx, q, out, all) }); err != nil {
		return nil, err
	}
	return out, nil
}

func (l Log) write(ctx context.Context, f func(q *loggen.Queries) error) error {
	tx, err := l.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(loggen.New(tx)); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// appendTo appends the records of out that order names, and sets their positions and times.
func appendTo(ctx context.Context, q *loggen.Queries, out []kernel.Record, order []int) error {
	count, bytes := map[int]int64{}, map[int]int64{}
	var partitions []int
	for _, i := range order {
		r := out[i]
		if count[r.Partition] == 0 {
			partitions = append(partitions, r.Partition)
		}
		count[r.Partition]++
		bytes[r.Partition] += r.Size()
	}
	next := map[int]int64{}
	for _, p := range partitions {
		last, err := q.AdvancePartition(ctx, loggen.AdvancePartitionParams{Partition: int64(p), Count: count[p], Bytes: bytes[p]})
		if err != nil {
			return err
		}
		next[p] = last - count[p]
	}
	for _, i := range order {
		r := &out[i]
		next[r.Partition]++
		r.Position = next[r.Partition]
		at, err := q.InsertRecord(ctx, loggen.InsertRecordParams{
			Partition: int64(r.Partition), Position: r.Position, ID: r.ID, Kind: string(r.Kind), Activity: r.Activity,
			Actor: r.Actor, Object: r.Object, Sender: r.Sender, Visibility: string(r.Visibility), CreateActivity: r.Create, Relayed: boolInt(r.Relayed),
			LdSignature: string(r.Signatures.LD), Proof: string(r.Signatures.Proof), Body: r.Body, Size: r.Size(),
		})
		if err != nil {
			return err
		}
		if r.Received, err = parseTime(at); err != nil {
			return err
		}
	}
	return nil
}

// AppendOnce implements recordlog.Inbound.
func (l Log) AppendOnce(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	out := slices.Clone(records)
	err := l.write(ctx, func(q *loggen.Queries) error {
		var fresh []int
		for i := range out {
			n, err := q.Ingest(ctx, out[i].ID)
			if err != nil {
				return err
			}
			if n == 1 {
				fresh = append(fresh, i)
			}
		}
		return appendTo(ctx, q, out, fresh)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Spill implements recordlog.Inbound.
func (l Log) Spill(ctx context.Context, id string, data []byte) error {
	return loggen.New(l.db.Write).Spill(ctx, loggen.SpillParams{ID: id, Data: data})
}

// Spilled implements recordlog.Inbound.
func (l Log) Spilled(ctx context.Context, id string) ([]byte, bool, error) {
	d, err := l.q().Spilled(ctx, id)
	if err != nil || len(d) == 0 {
		return nil, false, err
	}
	return d[0], true, nil
}

// RemoveSpilled implements recordlog.Inbound.
func (l Log) RemoveSpilled(ctx context.Context, id string) error {
	return loggen.New(l.db.Write).RemoveSpilled(ctx, id)
}

// ForgetInbound implements recordlog.Inbound.
func (l Log) ForgetInbound(ctx context.Context, ingested, spilled time.Duration) error {
	q := loggen.New(l.db.Write)
	seconds := func(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }
	if err := q.ForgetIngested(ctx, seconds(ingested)); err != nil {
		return err
	}
	return q.ForgetSpilled(ctx, seconds(spilled))
}

// Read implements recordlog.Log.
func (l Log) Read(ctx context.Context, partition int, after int64, limit int) ([]kernel.Record, error) {
	rows, err := l.q().ReadRecords(ctx, loggen.ReadRecordsParams{Partition: int64(partition), After: after, Max: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]kernel.Record, len(rows))
	for i, r := range rows {
		at, err := parseTime(r.ReceivedAt)
		if err != nil {
			return nil, err
		}
		out[i] = kernel.Record{
			ID: r.ID, Partition: int(r.Partition), Position: r.Position, Kind: kernel.Kind(r.Kind), Activity: r.Activity,
			Actor: r.Actor, Object: r.Object, Sender: r.Sender, Visibility: kernel.Visibility(r.Visibility), Create: r.CreateActivity, Relayed: r.Relayed != 0,
			Signatures: kernel.Signatures{LD: kernel.Verdict(r.LdSignature), Proof: kernel.Verdict(r.Proof)}, Body: r.Body, Received: at,
		}
	}
	return out, nil
}

// Tail implements recordlog.Log.
func (l Log) Tail(ctx context.Context, partition int) (int64, error) {
	t, err := l.q().Tail(ctx, int64(partition))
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
	return l.q().Before(ctx, loggen.BeforeParams{Partition: int64(partition), At: formatTime(at)})
}

// Expired implements recordlog.Log.
func (l Log) Expired(ctx context.Context, partition int, age time.Duration) (int64, error) {
	return l.q().Expired(ctx, loggen.ExpiredParams{Partition: int64(partition), AgeSeconds: seconds(age)})
}

// Trim implements recordlog.Log.
func (l Log) Trim(ctx context.Context, partition int, through int64) (int, error) {
	tx, err := l.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	q := loggen.New(tx)
	n, err := func() (int64, error) {
		r, err := q.TrimmedSize(ctx, loggen.TrimmedSizeParams{Partition: int64(partition), Through: through})
		if err != nil || r.Records == 0 {
			return 0, err
		}
		if err := q.TrimRecords(ctx, loggen.TrimRecordsParams{Partition: int64(partition), Through: through}); err != nil {
			return 0, err
		}
		return r.Records, q.ShrinkPartition(ctx, loggen.ShrinkPartitionParams{Partition: int64(partition), Bytes: r.Bytes})
	}()
	if err != nil {
		return 0, errors.Join(err, tx.Rollback())
	}
	return int(n), tx.Commit()
}

// Size implements recordlog.Log.
func (l Log) Size(ctx context.Context) (int64, error) { return l.q().Size(ctx) }

// Reset implements recordlog.Movable.
func (l Log) Reset(ctx context.Context, partition int, last int64) error {
	return l.write(ctx, func(q *loggen.Queries) error {
		if err := q.ClearPartition(ctx, int64(partition)); err != nil {
			return err
		}
		return q.PutPartition(ctx, loggen.PutPartitionParams{Partition: int64(partition), LastPosition: last})
	})
}

// Restore implements recordlog.Movable.
func (l Log) Restore(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	out := slices.Clone(records)
	all := make([]int, len(out))
	for i := range all {
		all[i] = i
	}
	err := l.write(ctx, func(q *loggen.Queries) error {
		if err := appendTo(ctx, q, out, all); err != nil {
			return err
		}
		for i, r := range out {
			if err := q.SetReceived(ctx, loggen.SetReceivedParams{ReceivedAt: formatTime(records[i].Received), Partition: int64(r.Partition), Position: r.Position}); err != nil {
				return err
			}
			out[i].Received = records[i].Received
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
