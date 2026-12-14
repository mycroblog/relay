// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"time"

	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// AttributeWait is how long a group with a condition waits for the attributes of a post to be filled: past it,
// they are unknown (ADR-0008 §4). Provisional until phase 9.
const AttributeWait = time.Minute

// Filtered tells whether a condition applies to a kind of record (ADR-0008 §2): new posts, boosts and edits, and
// pins and likes by the post they are about. Deletes, what takes something back (an Unpin too) and what is about
// the author go to everyone.
func Filtered(k kernel.Kind) bool {
	switch k {
	case kernel.Create, kernel.Update, kernel.Boost, kernel.ServerBoost, kernel.Pin, kernel.Like:
		return true
	}
	return false
}

// Facts are what the history holds of the post that a record is about.
type Facts struct {
	// Known tells that the attributes of the post as the record leaves it are known.
	Known bool
	Attrs filter.Attributes
	// Before holds the attributes before an edit, when the history still has them.
	Before *filter.Attributes
}

// Admits tells whether a record passes a normalized condition (ADR-0008 §2, §3). An edit passes when the post
// passed before or after it; a post whose attributes are not known passes no condition.
func Admits(c filter.Condition, k kernel.Kind, f Facts) bool {
	if c.Empty() || !Filtered(k) {
		return true
	}
	if f.Before != nil && c.Admits(*f.Before) {
		return true
	}
	return f.Known && c.Admits(f.Attrs)
}
