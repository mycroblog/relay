//go:build interop

package interop

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mycroblog/relay/test/interop/probe"
)

// TestFollowBack: Akkoma sends its posts only to a relay that follows it back (ADR-0006 §2). GoToSocial does
// not need it: its users push.
func TestFollowBack(t *testing.T) {
	relay := e.relays[samekeyHost]
	s := e.servers["akkoma"]
	arrived := func(within time.Duration) bool {
		p, err := s.post(t.Context(), unique("post"), "public")
		if err != nil {
			t.Fatal(err)
		}
		return sentTo(t, relay, "akkoma", within, func(r *probe.Received) bool { return r.Object == p.uri }) != nil
	}
	// Akkoma does what it was sent after it answered: its database tells when.
	follows := func(want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), arrives)
		defer cancel()
		if err := poll(ctx, func() (bool, error) {
			n, err := sql(ctx, s.db, fmt.Sprintf(s.followed, "'"+relay.Actor()+"'"))
			return n == want, err
		}); err != nil {
			t.Fatalf("Akkoma does not hold that %s of the relay follow it: %v", want, err)
		}
	}
	follows("1")
	if err := relay.UndoFollowBack(t.Context(), s.host); err != nil {
		t.Fatal(err)
	}
	follows("0")
	if arrived(quiet) {
		t.Error("Akkoma sends its posts without being followed")
	}
	if err := relay.FollowBack(t.Context(), s.host); err != nil {
		t.Fatal(err)
	}
	follows("1")
	if !arrived(arrives) {
		t.Error("Akkoma does not send its posts after being followed")
	}
	if err := relay.Save(statePath(relay)); err != nil {
		t.Fatal(err)
	}
}

// changeKey publishes the new key, tells every server with an Update signed by the old one, waits, and signs
// with the new one from then on.
func changeKey(t *testing.T, relay *probe.Relay, k probe.Key) {
	t.Helper()
	old := relay.Key()
	relay.SetKey(k)
	for _, to := range names() {
		d, err := relay.DeliverSigned(t.Context(), relay.Participant(e.servers[to].host).Inbox, relay.ActorUpdate(k), old, probe.Cavage)
		if err != nil || d.Status/100 != 2 {
			t.Errorf("%s: the Update of the relay's key: %d %.200s %v", to, d.Status, d.Body, err)
		}
	}
	if err := relay.Save(statePath(relay)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Second)
}

// announceFrom posts on every server and announces the posts with relay.
func announceFrom(t *testing.T, relay *probe.Relay, scenario string, want func(to string) bool) {
	t.Helper()
	for _, from := range []string{"my", "open"} {
		p, _, _ := publish(t, from)
		for _, to := range others(from) {
			deliver(t, relay, to, relay.Announce(p.uri))
		}
		observe(t, scenario, from, expect(from, want), yes(has, p.uri))
	}
}

func always(string) bool { return true }

// TestKeyChange: no delivery stops when the key changes the way ADR-0005 §5 decides.
func TestKeyChange(t *testing.T) {
	relay := e.relays[rotateHost]
	announceFrom(t, relay, "Before the key changes", always)
	k, err := probe.NewKey("https://" + rotateHost + "/actor#key-" + strings.ToLower(time.Now().UTC().Format("20060102t150405")))
	if err != nil {
		t.Fatal(err)
	}
	changeKey(t, relay, k)
	announceFrom(t, relay, "After the key changed with a new ID", always)
}

// TestKeyChangeSameID is the way ADR-0005 rejects: Misskey keeps the old key under the ID for hours.
func TestKeyChangeSameID(t *testing.T) {
	relay := e.relays[samekeyHost]
	p, _, _ := publish(t, "my")
	deliver(t, relay, "misskey", relay.Announce(p.uri))
	ctx := t.Context()
	deadline := time.Now().Add(quiet)
	for {
		ok, err := yes(has, p.uri)(ctx, e.servers["misskey"])
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Skip("Misskey still has the key from before the last run of this test; recreate the stack to run it again")
		}
		time.Sleep(time.Second)
	}
	announceFrom(t, relay, "Before the key changes under its ID", always)
	k, err := probe.NewKey(relay.Key().ID)
	if err != nil {
		t.Fatal(err)
	}
	changeKey(t, relay, k)
	announceFrom(t, relay, "After the key changed under its ID", func(to string) bool { return to != "misskey" })
}
