// SPDX-License-Identifier: AGPL-3.0-only

package recordlog

import (
	"context"
	"encoding/binary"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/valkey-io/valkey-go"

	port "github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// The pace of Valkey. Provisional until phase 9.
const (
	valkeyKeep    = time.Hour              // how long a record is held: the groups that keep up read it within it
	valkeyTimeout = 250 * time.Millisecond // one exchange: the database answers when Valkey does not
	valkeyRest    = 5 * time.Second        // how long Valkey is left alone after it failed
)

// Valkey aids the reading of a log in the database (ADR-0002 §5): what is appended to the log is written to Valkey
// too, and read from there. The log gives the positions, and tells everything else. All that Valkey holds may
// vanish at any time.
type Valkey struct {
	port.Log // in the database
	Client   valkey.Client
	// Prefix starts the keys. It holds the identity of the log, so that the records of another do not mix in.
	Prefix string
	Logger *slog.Logger

	restUntil atomic.Int64 // unix nanoseconds
}

var _ port.Log = (*Valkey)(nil)

// key names a record. The keys of a partition are in one slot of a cluster.
func (v *Valkey) key(partition int, position int64) string {
	return "{" + v.Prefix + ".log." + strconv.Itoa(partition) + "}." + strconv.FormatInt(position, 10)
}

func (v *Valkey) resting() bool { return time.Now().UnixNano() < v.restUntil.Load() }

func (v *Valkey) failed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	v.restUntil.Store(time.Now().Add(valkeyRest).UnixNano())
	v.Logger.WarnContext(ctx, "Valkey does not answer; the log is read from the database meanwhile", "error", err, "for", valkeyRest.String())
}

// Append implements port.Log.
func (v *Valkey) Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	out, err := v.Log.Append(ctx, records)
	if err != nil || v.resting() {
		return out, err
	}
	cmds := make(valkey.Commands, 0, len(out))
	for _, r := range out {
		if r.Received.IsZero() || r.Position == 0 {
			continue // the log does not tell yet what is needed
		}
		b, err := port.Encode(r)
		if err != nil {
			continue
		}
		b = binary.BigEndian.AppendUint64(b, uint64(r.Received.UnixNano())) //nolint:gosec // read back the same way
		cmds = append(cmds, v.Client.B().Set().Key(v.key(r.Partition, r.Position)).Value(valkey.BinaryString(b)).Ex(valkeyKeep).Build())
	}
	if len(cmds) == 0 {
		return out, nil
	}
	vctx, cancel := context.WithTimeout(ctx, valkeyTimeout)
	defer cancel()
	for _, res := range v.Client.DoMulti(vctx, cmds...) {
		if err := res.Error(); err != nil {
			v.failed(ctx, err)
			break
		}
	}
	return out, nil // the records are in the log, whatever became of Valkey
}

// Read implements port.Log. What Valkey holds without a gap from the first is given; when it lacks the first, the
// database is read.
func (v *Valkey) Read(ctx context.Context, partition int, after int64, limit int) ([]kernel.Record, error) {
	if v.resting() || limit <= 0 {
		return v.Log.Read(ctx, partition, after, limit)
	}
	keys := make([]string, limit)
	for i := range keys {
		keys[i] = v.key(partition, after+1+int64(i))
	}
	vctx, cancel := context.WithTimeout(ctx, valkeyTimeout)
	defer cancel()
	values, err := v.Client.Do(vctx, v.Client.B().Mget().Key(keys...).Build()).ToArray()
	if err != nil {
		v.failed(ctx, err)
		return v.Log.Read(ctx, partition, after, limit)
	}
	var out []kernel.Record
	for i, value := range values {
		s, err := value.ToString()
		if err != nil || len(s) < 8 {
			break
		}
		r, err := port.Decode([]byte(s[:len(s)-8]))
		if err != nil || r.Partition != partition {
			break
		}
		r.Position = after + 1 + int64(i)
		r.Received = time.Unix(0, int64(binary.BigEndian.Uint64([]byte(s[len(s)-8:])))).UTC() //nolint:gosec // as written
		out = append(out, r)
	}
	if len(out) == 0 {
		return v.Log.Read(ctx, partition, after, limit)
	}
	return out, nil
}

// Trim implements port.Log.
func (v *Valkey) Trim(ctx context.Context, partition int, through int64) (int, error) {
	n, err := v.Log.Trim(ctx, partition, through)
	if err != nil || n == 0 || v.resting() {
		return n, err
	}
	keys := make([]string, n)
	for i := range keys {
		keys[i] = v.key(partition, through-int64(i))
	}
	vctx, cancel := context.WithTimeout(ctx, valkeyTimeout)
	defer cancel()
	if err := v.Client.Do(vctx, v.Client.B().Unlink().Key(keys...).Build()).Error(); err != nil {
		v.failed(ctx, err) // they expire by themselves
	}
	return n, nil
}
