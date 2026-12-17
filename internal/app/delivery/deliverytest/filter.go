// SPDX-License-Identifier: AGPL-3.0-only

package deliverytest

import (
	"encoding/json"
	"fmt"
	"testing"

	app "github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

// record appends a record about a post, carried whole with the hashtags or, for nil, only as a URI, and returns
// the id of its activity.
func (b *bench) record(t *testing.T, kind kernel.Kind, n int, object string, tags []string) string {
	t.Helper()
	actor := "https://s.example/users/u0"
	id := fmt.Sprintf("%s/activities/%d", actor, n)
	doc := map[string]any{"id": id, "type": "Create", "actor": actor, "object": object}
	if tags != nil {
		doc["object"] = note(object, tags)
	}
	body, _ := json.Marshal(doc)
	if _, err := b.env.Log.Append(t.Context(), []kernel.Record{{
		ID: fmt.Sprintf("0190a000-0000-7000-8000-%012d", n), Partition: kernel.PartitionOf(actor), Kind: kind,
		Activity: id, Actor: actor, Object: object, Sender: "s.example", Visibility: kernel.Public,
		Signatures: kernel.Signatures{LD: kernel.Valid, Proof: kernel.Absent}, Body: body,
	}}); err != nil {
		t.Fatal(err)
	}
	return id
}

func (b *bench) conditioned(host string, c filter.Condition) {
	b.set(host, func(t *app.Target) { t.Condition = c.Normalized() })
}

func notes(n int) string { return fmt.Sprintf("https://s.example/users/u0/notes/%d", n) }

var goOnly = filter.Condition{IncludeTags: []string{"Go"}}

// conditions: a participant with a condition takes only the posts that pass it, once their attributes are known;
// one without takes everything without waiting.
func conditions(t *testing.T, b *bench) {
	b.join("plain.example", misskey)
	b.join("go.example", misskey)
	b.conditioned("go.example", goOnly)
	b.mu.Lock()
	b.fetched = map[string][]string{"https://x.example/notes/9": {"go"}}
	b.mu.Unlock()
	goPost := b.record(t, kernel.Create, 1, notes(1), []string{"go"})
	rust := b.record(t, kernel.Create, 2, notes(2), []string{"rust"})
	boostGo := b.record(t, kernel.Boost, 3, "https://x.example/notes/9", nil)
	boostDown := b.record(t, kernel.Boost, 4, "https://down.example/notes/1", nil)
	del := b.record(t, kernel.Delete, 5, notes(2), nil)
	b.run(t)
	inOrder(t, b.received("plain.example"), []string{goPost, rust, boostGo, boostDown, del})
	if got := b.received("go.example"); len(got) != 0 {
		t.Fatalf("did not wait for the attributes: %v", got)
	}
	b.fill(t)
	b.run(t)
	inOrder(t, b.received("go.example"), []string{goPost, boostGo, del})
	inOrder(t, b.received("plain.example"), []string{goPost, rust, boostGo, boostDown, del})
}

// edits: an edit goes where the post passed the condition before it or after it.
func edits(t *testing.T, b *bench) {
	b.join("go.example", misskey)
	b.conditioned("go.example", goOnly)
	created := b.record(t, kernel.Create, 1, notes(1), []string{"go"})
	out := b.record(t, kernel.Update, 2, notes(1), []string{"rust"})
	b.record(t, kernel.Create, 3, notes(3), []string{"rust"})
	in := b.record(t, kernel.Update, 4, notes(3), []string{"go"})
	b.record(t, kernel.Create, 5, notes(5), []string{"rust"})
	b.record(t, kernel.Update, 6, notes(5), []string{"rust"})
	unknownBefore := b.record(t, kernel.Update, 7, notes(7), []string{"go"})
	b.record(t, kernel.Update, 8, notes(8), []string{"rust"})
	b.fill(t)
	b.run(t)
	inOrder(t, b.received("go.example"), []string{created, out, in, unknownBefore})
}

// relayConditioned: the relay's condition holds for everyone, who all wait for the attributes; what is not known
// goes to no one (ADR-0008 §4).
func relayConditioned(t *testing.T, b *bench) {
	b.join("plain.example", misskey)
	b.mu.Lock()
	b.condition = goOnly
	b.fetched = map[string][]string{"https://x.example/notes/9": {"go"}}
	b.mu.Unlock()
	goPost := b.record(t, kernel.Create, 1, notes(1), []string{"go"})
	b.record(t, kernel.Create, 2, notes(2), []string{"rust"})
	b.record(t, kernel.Boost, 3, "https://down.example/notes/1", nil)
	boostGo := b.record(t, kernel.Boost, 4, "https://x.example/notes/9", nil)
	likeGo := b.record(t, kernel.Like, 5, notes(1), nil)
	b.record(t, kernel.Like, 6, "https://down.example/notes/2", nil)
	del := b.record(t, kernel.Delete, 7, notes(2), nil)
	unpin := b.record(t, kernel.Unpin, 8, notes(2), nil)
	b.run(t)
	if got := b.received("plain.example"); len(got) != 0 {
		t.Fatalf("did not wait for the attributes: %v", got)
	}
	b.fill(t)
	b.run(t)
	inOrder(t, b.received("plain.example"), []string{goPost, boostGo, likeGo, del, unpin})
}

// unknown: past the wait, what was not filled goes as not known: not to those with a condition.
func unknown(t *testing.T, b *bench) {
	b.join("plain.example", misskey)
	b.join("go.example", misskey)
	b.conditioned("go.example", goOnly)
	goPost := b.record(t, kernel.Create, 1, notes(1), []string{"go"})
	del := b.record(t, kernel.Delete, 2, notes(1), nil)
	b.run(t)
	if got := b.received("go.example"); len(got) != 0 {
		t.Fatalf("did not wait: %v", got)
	}
	p := kernel.PartitionOf("https://s.example/users/u0")
	recs, err := b.env.Log.Read(t.Context(), p, 0, 10)
	if err != nil || len(recs) != 2 {
		t.Fatal(recs, err)
	}
	b.runAt(t, recs[1].Received.Add(delivery.AttributeWait))
	inOrder(t, b.received("go.example"), []string{del})
	inOrder(t, b.received("plain.example"), []string{goPost, del})
	// What is filled later is not sent again.
	b.fill(t)
	b.run(t)
	inOrder(t, b.received("go.example"), []string{del})
}

// moves: a participant that gets or loses a condition moves to another group; what was taken before the move
// comes from the group it left, what was taken after from the new one, judged by the condition it has when it
// goes (ADR-0004 §1, ADR-0008 §5). Nothing is lost and nothing comes twice.
func moves(t *testing.T, b *bench) {
	b.join("mover.example", misskey)
	move := func(c filter.Condition) {
		at := b.between(t)
		b.set("mover.example", func(t *app.Target) {
			t.Condition = c.Normalized()
			t.Moves = append(t.Moves, app.Move{At: at, Conditioned: !c.Empty()})
		})
	}
	first := b.record(t, kernel.Create, 1, notes(1), []string{"rust"})
	b.fill(t)
	b.run(t)
	// Taken before the move but not delivered yet: the group it leaves delivers it.
	before := b.record(t, kernel.Create, 2, notes(2), []string{"go"})
	move(goOnly)
	after := b.record(t, kernel.Create, 3, notes(3), []string{"go"})
	b.record(t, kernel.Create, 4, notes(4), []string{"rust"})
	b.fill(t)
	b.run(t)
	inOrder(t, b.received("mover.example"), []string{first, before, after})
	// And back.
	left := b.record(t, kernel.Create, 5, notes(5), []string{"rust"})
	move(filter.Condition{})
	back := b.record(t, kernel.Create, 6, notes(6), []string{"rust"})
	b.fill(t)
	b.run(t)
	inOrder(t, b.received("mover.example"), []string{first, before, after, left, back})
}
