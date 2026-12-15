// SPDX-License-Identifier: AGPL-3.0-only

package recordlog

import (
	"context"
	"errors"
	"fmt"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// moveBatch is how many records are moved at once.
const moveBatch = 100

// ErrNotEmpty means that the log that is to take over the records holds some.
var ErrNotEmpty = errors.New("the log that is to take over holds records already")

// Move copies every record that from holds to to, with its position, so that what the delivery keeps of positions
// holds for to as it did for from (ADR-0002 §9). Nothing may run on either meanwhile. A log that holds records is
// emptied only when replace is set. It returns how many records it copied.
func Move(ctx context.Context, from Log, to Movable, replace bool) (int, error) {
	if !replace {
		n, err := to.Size(ctx)
		if err != nil {
			return 0, err
		}
		if n > 0 {
			return 0, ErrNotEmpty
		}
	}
	total := 0
	for p := range kernel.Partitions {
		n, err := movePartition(ctx, from, to, p)
		total += n
		if err != nil {
			return total, fmt.Errorf("partition %d: %w", p, err)
		}
	}
	return total, nil
}

func movePartition(ctx context.Context, from Log, to Movable, p int) (int, error) {
	tail, err := from.Tail(ctx, p)
	if err != nil {
		return 0, err
	}
	recs, err := from.Read(ctx, p, 0, moveBatch)
	if err != nil {
		return 0, err
	}
	last := tail // nothing is held: the next goes on after it
	if len(recs) > 0 {
		last = recs[0].Position - 1
	}
	if err := to.Reset(ctx, p, last); err != nil {
		return 0, err
	}
	n := 0
	for len(recs) > 0 {
		out, err := to.Restore(ctx, recs)
		if err != nil {
			return n, err
		}
		for i := range out {
			if out[i].Position != recs[i].Position {
				return n, fmt.Errorf("the record at %d came to %d", recs[i].Position, out[i].Position)
			}
		}
		n += len(recs)
		if recs, err = from.Read(ctx, p, recs[len(recs)-1].Position, moveBatch); err != nil {
			return n, err
		}
	}
	if at, err := to.Tail(ctx, p); err != nil || at != tail {
		return n, errors.Join(fmt.Errorf("the last position is %d, not %d", at, tail), err)
	}
	return n, nil
}
