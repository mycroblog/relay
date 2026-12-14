// SPDX-License-Identifier: AGPL-3.0-only

package attribute

import (
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Facts reads what the history of a post, oldest first, says for a record (ADR-0008 §2, §3). A new post and an
// edit are judged by what the record itself left, an edit also by the post before it; a boost, a pin and a like
// by the post as the history last knew it before the record, or else as it first knew it after.
func Facts(r kernel.Record, history []Entry) delivery.Facts {
	var own, before, after *Entry
	for i := range history {
		e := &history[i]
		switch {
		case e.Record == r.ID:
			own = e
		case !e.Known:
		case e.Received.Before(r.Received):
			before = e
		case after == nil:
			after = e
		}
	}
	var f delivery.Facts
	switch r.Kind {
	case kernel.Create, kernel.Update:
		if own != nil && own.Known {
			f.Known, f.Attrs = true, own.Attrs
		}
		if r.Kind == kernel.Update && before != nil {
			f.Before = &before.Attrs
		}
	default:
		for _, e := range []*Entry{own, before, after} {
			if e != nil && e.Known {
				f.Known, f.Attrs = true, e.Attrs
				break
			}
		}
	}
	return f
}
