// SPDX-License-Identifier: AGPL-3.0-only

// Package recordlog holds the adapters of the log outside the state database (ADR-0002): NATS JetStream as the log
// itself, and Valkey as an aid to reading the log in the database.
package recordlog

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	port "github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// NATS is the log in NATS JetStream: one stream per partition, whose sequence numbers are the positions (ADR-0002
// §4). The streams come from Apply, not from the relay that serves (ADR-0002 §10).
type NATS struct {
	conn     *nats.Conn
	js       jetstream.JetStream
	prefix   string
	replicas int

	mu   sync.Mutex
	seen map[int]int64 // the last position known of each partition: an answer that knows less is late
}

var _ port.Movable = (*NATS)(nil)

// ErrBehind means that the replicas that answered do not have yet what the log took: it is tried again.
var ErrBehind = errors.New("recordlog: the replicas of NATS that answered are behind")

// identityKey is where a stream's metadata holds the identity of the log.
const identityKey = "relay-log"

const (
	ackTimeout  = 5 * time.Second
	behindTries = 5
	behindWait  = 100 * time.Millisecond
	// natsOverhead is what a stream's files hold of a message besides its subject and data.
	natsOverhead = 30
)

// NewNATS returns the log over the connection. prefix starts the names of its streams and subjects.
func NewNATS(conn *nats.Conn, prefix string, replicas int) (*NATS, error) {
	js, err := jetstream.New(conn, jetstream.WithPublishAsyncTimeout(ackTimeout))
	if err != nil {
		return nil, err
	}
	return &NATS{conn: conn, js: js, prefix: prefix, replicas: replicas, seen: map[int]int64{}}, nil
}

func (l *NATS) stream(p int) string  { return fmt.Sprintf("%s-log-%03d", l.prefix, p) }
func (l *NATS) subject(p int) string { return fmt.Sprintf("%s.log.%03d", l.prefix, p) }

func (l *NATS) config(p int, identity string) jetstream.StreamConfig {
	return jetstream.StreamConfig{
		Name: l.stream(p), Subjects: []string{l.subject(p)}, Description: "The relay's log (ADR-0002)",
		Storage: jetstream.FileStorage, Replicas: l.replicas, Retention: jetstream.LimitsPolicy, Discard: jetstream.DiscardNew,
		AllowDirect: true, Metadata: map[string]string{identityKey: identity},
	}
}

// Apply makes the streams that are missing, and brings the others to the configuration. It returns the identity of
// the log.
func (l *NATS) Apply(ctx context.Context) (string, error) {
	identity := ""
	for p := range kernel.Partitions {
		s, err := l.js.Stream(ctx, l.stream(p))
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if id := s.CachedInfo().Config.Metadata[identityKey]; id != "" {
			identity = id
			break
		}
	}
	if identity == "" {
		identity = "nats:" + rand.Text()
	}
	for p := range kernel.Partitions {
		if _, err := l.js.CreateOrUpdateStream(ctx, l.config(p, identity)); err != nil {
			return "", fmt.Errorf("stream %s: %w", l.stream(p), err)
		}
	}
	return identity, l.payload()
}

// Check finds what is missing or not configured as Apply does, and returns the identity of the log.
func (l *NATS) Check(ctx context.Context) (string, error) {
	identity := ""
	for p := range kernel.Partitions {
		s, err := l.js.Stream(ctx, l.stream(p))
		if err != nil {
			return "", fmt.Errorf("stream %s: %w", l.stream(p), err)
		}
		c := s.CachedInfo().Config
		id := c.Metadata[identityKey]
		switch {
		case id == "" || identity != "" && id != identity:
			return "", fmt.Errorf("stream %s: not of this log", c.Name)
		case c.Replicas != l.replicas:
			return "", fmt.Errorf("stream %s: %d replicas, not %d", c.Name, c.Replicas, l.replicas)
		case c.Storage != jetstream.FileStorage:
			return "", fmt.Errorf("stream %s: not stored in files", c.Name)
		case !c.AllowDirect:
			return "", fmt.Errorf("stream %s: direct gets are not allowed", c.Name)
		case c.Retention != jetstream.LimitsPolicy || c.MaxAge != 0 || c.MaxMsgs > 0 || c.MaxBytes > 0 || c.MaxMsgsPerSubject > 0:
			return "", fmt.Errorf("stream %s: it drops records by a limit of its own", c.Name)
		case !slices.Equal(c.Subjects, []string{l.subject(p)}):
			return "", fmt.Errorf("stream %s: its subject is not %s", c.Name, l.subject(p))
		}
		identity = id
	}
	return identity, l.payload()
}

// payload checks that the server takes the largest record.
func (l *NATS) payload() error {
	if n := l.conn.MaxPayload(); n < port.MaxEncoded {
		return fmt.Errorf("NATS takes messages up to %d bytes, and a record may have %d: raise max_payload of the server", n, port.MaxEncoded)
	}
	return nil
}

// Append implements port.Log. One connection sends the records in order, and nothing is sent a second time, so that
// the positions keep it.
func (l *NATS) Append(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	out := slices.Clone(records)
	for i := range out {
		out[i].Received = time.Time{} // NATS tells it
	}
	return l.append(ctx, out)
}

func (l *NATS) append(ctx context.Context, out []kernel.Record) ([]kernel.Record, error) {
	data := make([][]byte, len(out))
	for i, r := range out {
		b, err := port.Encode(r)
		if err != nil {
			return nil, err
		}
		data[i] = b
	}
	acks := make([]jetstream.PubAckFuture, len(out))
	for i, r := range out {
		var err error
		if acks[i], err = l.js.PublishAsync(l.subject(r.Partition), data[i], jetstream.WithRetryAttempts(0)); err != nil {
			return nil, err
		}
	}
	for i := range out {
		select {
		case a := <-acks[i].Ok():
			out[i].Position = int64(a.Sequence) //nolint:gosec // a stream does not count that far
			l.know(out[i].Partition, out[i].Position)
		case err := <-acks[i].Err():
			return nil, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return out, nil
}

// know remembers that the partition reached the position, and reports whether the position is as far as known.
func (l *NATS) know(p int, at int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if at < l.seen[p] {
		return false
	}
	l.seen[p] = at
	return true
}

// state is the state of a stream: the positions held, and the server's time.
type state struct {
	first, last, held int64
	now               time.Time
}

func (l *NATS) stateOf(p int, i *jetstream.StreamInfo) (state, error) {
	s := state{first: int64(i.State.FirstSeq), last: int64(i.State.LastSeq), held: int64(i.State.Msgs), now: i.TimeStamp} //nolint:gosec // as above
	if !l.know(p, s.last) {
		return s, ErrBehind
	}
	return s, nil
}

// retry does f again while the replicas that answer are behind.
func retry[T any](ctx context.Context, f func() (T, error)) (T, error) {
	for n := 1; ; n++ {
		v, err := f()
		if !errors.Is(err, ErrBehind) || n == behindTries {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(behindWait):
		}
	}
}

func (l *NATS) state(ctx context.Context, p int) (state, error) {
	return retry(ctx, func() (state, error) {
		s, err := l.js.Stream(ctx, l.stream(p))
		if err != nil {
			return state{}, err
		}
		return l.stateOf(p, s.CachedInfo())
	})
}

// get asks any replica for messages of the partition.
func (l *NATS) get(ctx context.Context, p int, req map[string]any) ([]kernel.Record, error) {
	recs, _, err := l.stamped(ctx, p, req)
	return recs, err
}

// stamped is get, with the time that NATS took the last of the messages.
func (l *NATS) stamped(ctx context.Context, p int, req map[string]any) (out []kernel.Record, stamp time.Time, err error) {
	req["next_by_subj"] = l.subject(p)
	body, err := json.Marshal(req)
	if err != nil {
		return nil, stamp, err
	}
	ctx, cancel := context.WithTimeout(ctx, ackTimeout)
	defer cancel()
	inbox := l.conn.NewInbox()
	sub, err := l.conn.SubscribeSync(inbox)
	if err != nil {
		return nil, stamp, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := l.conn.PublishRequest("$JS.API.DIRECT.GET."+l.stream(p), inbox, body); err != nil {
		return nil, stamp, err
	}
	for {
		m, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			return nil, stamp, err
		}
		if status := m.Header.Get("Status"); status != "" {
			switch status {
			case "204", "404": // the end of the batch; nothing found
				return out, stamp, nil
			}
			return nil, stamp, fmt.Errorf("recordlog: NATS answered %s %s", status, m.Header.Get("Description"))
		}
		r, err := port.Decode(m.Data)
		if err != nil {
			return nil, stamp, err
		}
		if r.Position, err = strconv.ParseInt(m.Header.Get("Nats-Sequence"), 10, 64); err != nil {
			return nil, stamp, err
		}
		if stamp, err = time.Parse(time.RFC3339Nano, m.Header.Get("Nats-Time-Stamp")); err != nil {
			return nil, stamp, err
		}
		if r.Received.IsZero() { // else it came from another log (Restore)
			r.Received = stamp.UTC()
		}
		out = append(out, r)
	}
}

// Read implements port.Log. A replica that is behind has the first part of what the log has: what it gives is right,
// but that it has nothing is checked with the leader.
func (l *NATS) Read(ctx context.Context, partition int, after int64, limit int) ([]kernel.Record, error) {
	return retry(ctx, func() ([]kernel.Record, error) {
		recs, err := l.get(ctx, partition, map[string]any{"seq": after + 1, "batch": limit})
		if err != nil || len(recs) > 0 {
			return recs, err
		}
		s, err := l.state(ctx, partition)
		if err == nil && s.held > 0 && s.last > after {
			err = ErrBehind
		}
		return nil, err
	})
}

// Tail implements port.Log.
func (l *NATS) Tail(ctx context.Context, partition int) (int64, error) {
	s, err := l.state(ctx, partition)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return 0, nil // a number that is no partition
	}
	return s.last, err
}

// infos lists the streams of the log by partition.
func (l *NATS) infos(ctx context.Context, f func(p int, i *jetstream.StreamInfo)) error {
	list := l.js.ListStreams(ctx, jetstream.WithStreamListSubject(l.prefix+".log.*"))
	for i := range list.Info() {
		n, ok := strings.CutPrefix(i.Config.Name, l.prefix+"-log-")
		if p, err := strconv.Atoi(n); ok && err == nil {
			f(p, i)
		}
	}
	return list.Err()
}

// Tails implements port.Log. A partition whose stream does not answer counts as far as this process knows of it.
func (l *NATS) Tails(ctx context.Context) (map[int]int64, error) {
	if err := l.infos(ctx, func(p int, i *jetstream.StreamInfo) { _, _ = l.stateOf(p, i) }); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[int]int64{}
	for p, at := range l.seen {
		if at > 0 {
			out[p] = at
		}
	}
	return out, nil
}

// before returns the last position before the first record held that was taken at or after the time: the last
// position when there is none.
func (l *NATS) before(ctx context.Context, p int, s state, at time.Time) (int64, error) {
	if s.held == 0 {
		return s.last, nil
	}
	return retry(ctx, func() (int64, error) {
		recs, err := l.get(ctx, p, map[string]any{"start_time": at.UTC().Format(time.RFC3339Nano), "batch": 1})
		if err != nil {
			return 0, err
		}
		if len(recs) > 0 {
			return recs[0].Position - 1, nil
		}
		// Nothing at or after the time, if the replica has the last record.
		recs, stamp, err := l.stamped(ctx, p, map[string]any{"seq": s.last, "batch": 1})
		if err == nil && (len(recs) == 0 || !stamp.Before(at)) {
			err = ErrBehind
		}
		return s.last, err
	})
}

// Before implements port.Log.
func (l *NATS) Before(ctx context.Context, partition int, at time.Time) (int64, error) {
	s, err := l.state(ctx, partition)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return l.before(ctx, partition, s, at)
}

// Expired implements port.Log.
func (l *NATS) Expired(ctx context.Context, partition int, age time.Duration) (int64, error) {
	s, err := l.state(ctx, partition)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return 0, nil
	}
	if err != nil || s.held == 0 {
		return 0, err
	}
	return l.before(ctx, partition, s, s.now.Add(-age))
}

// Trim implements port.Log.
func (l *NATS) Trim(ctx context.Context, partition int, through int64) (int, error) {
	s, err := l.state(ctx, partition)
	if err != nil {
		return 0, err
	}
	// Not past the last: the stream would go on from there.
	through = min(through, s.last)
	if s.held == 0 || through < s.first {
		return 0, nil
	}
	return l.purge(ctx, partition, through+1)
}

// purge removes what is before the position, and returns how many it removed.
func (l *NATS) purge(ctx context.Context, partition int, before int64) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, ackTimeout)
	defer cancel()
	body, err := json.Marshal(map[string]any{"seq": before})
	if err != nil {
		return 0, err
	}
	m, err := l.conn.RequestWithContext(ctx, "$JS.API.STREAM.PURGE."+l.stream(partition), body)
	if err != nil {
		return 0, err
	}
	var answer struct {
		Purged int                 `json:"purged"`
		Error  *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(m.Data, &answer); err != nil {
		return 0, err
	}
	if answer.Error != nil {
		return 0, answer.Error
	}
	return answer.Purged, nil
}

// Size implements port.Log.
func (l *NATS) Size(ctx context.Context) (int64, error) {
	var size int64
	err := l.infos(ctx, func(p int, i *jetstream.StreamInfo) {
		each := int64(natsOverhead + port.Overhead + len(l.subject(p)))
		size += int64(i.State.Bytes) - int64(i.State.Msgs)*each //nolint:gosec // as above
	})
	return max(size, 0), err
}

// Prefix is what the names of the log's streams start with.
func (l *NATS) Prefix() string { return l.prefix }

// Reset implements port.Movable: the stream is made again.
func (l *NATS) Reset(ctx context.Context, partition int, last int64) error {
	s, err := l.js.Stream(ctx, l.stream(partition))
	if err != nil {
		return err
	}
	if err := l.js.DeleteStream(ctx, l.stream(partition)); err != nil {
		return err
	}
	if _, err := l.js.CreateStream(ctx, l.config(partition, s.CachedInfo().Config.Metadata[identityKey])); err != nil {
		return err
	}
	l.mu.Lock()
	delete(l.seen, partition)
	l.mu.Unlock()
	if last == 0 {
		return nil
	}
	// The positions go on from the last.
	_, err = l.purge(ctx, partition, last+1)
	return err
}

// Restore implements port.Movable. NATS gives its own time too, by which the record expires later than it would
// have.
func (l *NATS) Restore(ctx context.Context, records []kernel.Record) ([]kernel.Record, error) {
	return l.append(ctx, slices.Clone(records))
}
