// SPDX-License-Identifier: AGPL-3.0-only

package intake_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// servers are the senders of the activities in testdata, captured from the servers of test/interop
// (INTEROP_CAPTURE): the host, and the actor that joined.
var servers = map[string]intake.Sender{
	"akkoma":   {Host: "akkoma.test", ServerActor: "https://akkoma.test/relay"},
	"gts":      {Host: "gts.test", ServerActor: "https://gts.test/users/gts.test"},
	"mastodon": {Host: "mastodon.test", ServerActor: "https://mastodon.test/actor"},
	"misskey":  {Host: "misskey.test", ServerActor: "https://misskey.test/users/aupakpioyyv90006"},
	"my":       {Host: "my.test", ServerActor: "https://my.test/ap/actors/01a26f0b-1cd3-76e0-8380-7feb3f254616"},
	"open":     {Host: "open.test", ServerActor: "https://open.test/actor"},
}

// TestCaptured reads what the real servers send to a relay: each file is named <server>-<kind>[-unlisted].json.
func TestCaptured(t *testing.T) {
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) < 20 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		server, rest, _ := strings.Cut(name, "-")
		kind, unlisted := strings.CutSuffix(rest, "-unlisted")
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		d, drop, err := intake.Classify(body, servers[server])
		if err != nil || drop != "" || d.Kind != kernel.Kind(kind) {
			t.Errorf("%s: kind %q drop %q %v", name, d.Kind, drop, err)
			continue
		}
		want := kernel.Unknown
		switch d.Kind {
		case kernel.Create, kernel.Update, kernel.Boost:
			want = kernel.Public
			if unlisted {
				want = kernel.Unlisted
			}
		}
		if d.Visibility != want {
			t.Errorf("%s: visibility %q", name, d.Visibility)
		}
		if (d.Kind == kernel.Create || d.Kind == kernel.Update) && d.Post == nil {
			t.Errorf("%s: no attributes", name)
		}
		// Sent by another participant, none of it is relayed.
		if _, drop, _ := intake.Classify(body, intake.Sender{Host: "other.test", ServerActor: "https://other.test/actor"}); drop != intake.NotOwn {
			t.Errorf("%s from another host: %q", name, drop)
		}
	}
}
