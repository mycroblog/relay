// SPDX-License-Identifier: AGPL-3.0-only

package intake

import (
	"encoding/json"
	"slices"

	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// postTypes are the types of the objects whose attributes a condition reads.
var postTypes = []string{"Note", "Article", "Page", "Question", "Image", "Video", "Audio", "Event"}

// Carried reads the attributes of the post that a Create or an Update carries whole; ok is false when it carries
// only a URI (ADR-0008 §4).
func Carried(body []byte) (attrs filter.Attributes, ok bool) {
	var a activity
	if json.Unmarshal(body, &a) != nil {
		return filter.Attributes{}, false
	}
	obj, embedded := readObject(a.Object)
	if !embedded {
		return filter.Attributes{}, false
	}
	return *attributes(obj), true
}

// Fetched reads the attributes of a post fetched by its URI. ok is false when the document is not a post with that
// id: what the relay fetched for one post never stands for another.
func Fetched(doc []byte, uri string) (attrs filter.Attributes, ok bool) {
	obj, ok := readObject(doc)
	if !ok || obj.ID != uri || !overlap(names(obj.Type), postTypes) {
		return filter.Attributes{}, false
	}
	if by := refs(obj.AttributedTo); len(by) > 0 && !slices.ContainsFunc(by, func(a string) bool { return Host(a) == Host(uri) }) {
		return filter.Attributes{}, false
	}
	return *attributes(obj), true
}
