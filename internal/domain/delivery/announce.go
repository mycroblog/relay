// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"encoding/json"

	"github.com/mycroblog/relay/internal/domain/kernel"
)

// Relay is the relay as its Announces name it.
type Relay struct {
	Actor     string // https://<host>/actor
	Followers string // https://<host>/followers
	Host      string
}

// Announce makes the relay's Announce of a record (ADR-0007 §1): to the relay's followers, cc empty, the object a
// URI. Its id comes from the record, so that it is the same for every receiver and every try.
func Announce(relay Relay, r kernel.Record, form Form) []byte {
	object := r.Object
	if form == AnnounceCreate {
		object = r.Create
	}
	b, err := json.Marshal(map[string]any{
		"@context":  "https://www.w3.org/ns/activitystreams",
		"id":        "https://" + relay.Host + "/activities/" + r.ID + "/" + string(form),
		"type":      "Announce",
		"actor":     relay.Actor,
		"to":        []string{relay.Followers},
		"cc":        []string{},
		"object":    object,
		"published": r.Received.UTC().Format("2006-01-02T15:04:05Z"),
	})
	if err != nil {
		panic(err) // strings only
	}
	return b
}

// Body returns what is sent of a record in a form.
func Body(relay Relay, r kernel.Record, form Form) []byte {
	if form == AsOriginal {
		return r.Body
	}
	return Announce(relay, r, form)
}
