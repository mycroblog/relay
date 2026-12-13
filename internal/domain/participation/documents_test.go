// SPDX-License-Identifier: AGPL-3.0-only

package participation_test

import (
	"testing"

	p "github.com/mycroblog/relay/internal/domain/participation"
)

func TestParseActor(t *testing.T) {
	// Akkoma 3.20's relay actor, freshly installed: a null inbox and a shared one.
	a, err := p.ParseActor([]byte(`{"id":"https://akkoma.example/relay","type":"Application","inbox":null,"endpoints":{"sharedInbox":"https://akkoma.example/inbox"}}`))
	if err != nil || a.Inbox != "" || a.SharedInbox != "https://akkoma.example/inbox" || a.Type != "Application" {
		t.Fatalf("%+v %v", a, err)
	}
	for _, bad := range []string{
		`{"type":"Application"}`,
		`{"id":"https://a.example/actor"}`,
		`{"id":"https://a.example/actor","type":"Application","inbox":"https://b.example/inbox"}`,
		`[]`,
	} {
		if _, err := p.ParseActor([]byte(bad)); err == nil {
			t.Errorf("%s", bad)
		}
	}
}

func TestNodeinfo(t *testing.T) {
	href, err := p.NodeinfoLink([]byte(`{"links":[{"rel":"http://nodeinfo.diaspora.software/ns/schema/2.0","href":"https://a.example/nodeinfo/2.0"},
		{"rel":"http://nodeinfo.diaspora.software/ns/schema/2.1","href":"https://a.example/nodeinfo/2.1"},
		{"rel":"http://nodeinfo.diaspora.software/ns/schema/2.2","href":"http://a.example/nodeinfo/2.2"}]}`))
	if err != nil || href != "https://a.example/nodeinfo/2.1" {
		t.Errorf("%s %v", href, err)
	}
	name, version, err := p.ParseNodeinfo([]byte(`{"software":{"name":"mastodon","version":"4.7.3\u0000"}}`))
	if err != nil || name != "mastodon" || version != "4.7.3" {
		t.Errorf("%q %q %v", name, version, err)
	}
}
