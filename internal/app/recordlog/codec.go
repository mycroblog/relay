// SPDX-License-Identifier: AGPL-3.0-only

package recordlog

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Overhead is how much longer an encoded record is than its Size: the same for every record, so that a broker that
// tells the bytes it holds tells the size of the records too (ADR-0011 §4).
const Overhead = 1 + 4 + 1 + 8 + 4*word + 6*4

// MaxEncoded is the largest an encoded record is: an activity, with its ids and hosts.
const MaxEncoded = intake.MaxActivity + 6*intake.MaxURI + Overhead

// word is the width of a short word in an encoded record.
const word = 16

// version is the first byte of an encoded record.
const version = 1

// ErrEncoding means that the bytes are not a record that this version of the relay reads.
var ErrEncoding = errors.New("recordlog: not a record")

// Encode writes a record as brokers hold it, without its position. The time it was received is there when it has one:
// for a record that was in a log before.
func Encode(r kernel.Record) ([]byte, error) {
	if r.Partition < 0 || r.Partition > math.MaxInt32 {
		return nil, fmt.Errorf("recordlog: partition %d", r.Partition)
	}
	b := make([]byte, 0, int64(Overhead)+r.Size())
	b = append(b, version)
	b = binary.BigEndian.AppendUint32(b, uint32(r.Partition)) //nolint:gosec // checked above
	if r.Relayed {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	var at int64
	if !r.Received.IsZero() {
		at = r.Received.UnixNano()
	}
	b = binary.BigEndian.AppendUint64(b, uint64(at)) //nolint:gosec // read back the same way
	for _, s := range []string{string(r.Kind), string(r.Visibility), string(r.Signatures.LD), string(r.Signatures.Proof)} {
		if len(s) > word {
			return nil, fmt.Errorf("recordlog: the word %q is too long", s)
		}
		b = append(b, s...)
		b = append(b, make([]byte, word-len(s))...)
	}
	texts := []string{r.ID, r.Activity, r.Actor, r.Object, r.Sender, r.Create}
	for _, s := range texts {
		if uint64(len(s)) > math.MaxUint32 {
			return nil, errors.New("recordlog: a text is too long")
		}
		b = binary.BigEndian.AppendUint32(b, uint32(len(s))) //nolint:gosec // checked above
	}
	for _, s := range texts {
		b = append(b, s...)
	}
	return append(b, r.Body...), nil
}

// Decode reads what Encode wrote.
func Decode(b []byte) (kernel.Record, error) {
	if len(b) < Overhead || b[0] != version {
		return kernel.Record{}, ErrEncoding
	}
	r := kernel.Record{Partition: int(binary.BigEndian.Uint32(b[1:])), Relayed: b[5] == 1}
	if at := int64(binary.BigEndian.Uint64(b[6:])); at != 0 { //nolint:gosec // as written
		r.Received = time.Unix(0, at).UTC()
	}
	b = b[14:]
	short := func() string {
		s := string(bytes.TrimRight(b[:word], "\x00"))
		b = b[word:]
		return s
	}
	r.Kind, r.Visibility = kernel.Kind(short()), kernel.Visibility(short())
	r.Signatures = kernel.Signatures{LD: kernel.Verdict(short()), Proof: kernel.Verdict(short())}
	texts := []*string{&r.ID, &r.Activity, &r.Actor, &r.Object, &r.Sender, &r.Create}
	lens, rest := b[:4*len(texts)], b[4*len(texts):]
	for i, s := range texts {
		n := uint64(binary.BigEndian.Uint32(lens[4*i:]))
		if n > uint64(len(rest)) {
			return kernel.Record{}, ErrEncoding
		}
		*s, rest = string(rest[:n]), rest[n:]
	}
	r.Body = bytes.Clone(rest)
	return r, nil
}
