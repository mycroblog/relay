// SPDX-License-Identifier: AGPL-3.0-only

package participation_test

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/participation"
)

// softwareStore is the part of the store that the reader uses, with one server that is always due.
type softwareStore struct {
	participation.Store
	software participation.Software
	reads    int
}

func (s *softwareStore) SoftwareDue(context.Context, time.Duration, int) ([]string, error) {
	return []string{"a.example"}, nil
}

func (s *softwareStore) Participant(context.Context, string) (participation.Record, bool, error) {
	return participation.Record{Software: s.software}, true, nil
}

func (s *softwareStore) SetSoftware(_ context.Context, _ string, sw participation.Software) error {
	s.software, s.reads = sw, s.reads+1
	return nil
}

// nodeinfo answers as a server that runs Akkoma, unless it is down.
type nodeinfo struct{ down bool }

func (n *nodeinfo) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	switch {
	case n.down:
		return &outbound.Response{Status: http.StatusBadGateway}, nil
	case strings.HasPrefix(r.URL.Path, "/.well-known/"):
		return &outbound.Response{Status: http.StatusOK, Body: []byte(`{"links":[{"rel":"http://nodeinfo.diaspora.software/ns/schema/2.0","href":"https://a.example/nodeinfo/2.0"}]}`)}, nil
	}
	return &outbound.Response{Status: http.StatusOK, Body: []byte(`{"version":"2.0","software":{"name":"akkoma","version":"3.20.0"}}`)}, nil
}

// TestSoftwareStaysWhileDown: a failed reading is an attempt, and leaves what was read before.
func TestSoftwareStaysWhileDown(t *testing.T) {
	store, server := &softwareStore{}, &nodeinfo{}
	r := &participation.SoftwareReader{Store: store, Client: server, Log: slog.New(slog.DiscardHandler)}
	want := participation.Software{Name: "akkoma", Version: "3.20.0"}
	for i, down := range []bool{false, true, false} {
		server.down = down
		r.ReadDue(t.Context())
		if store.software != want || store.reads != i+1 {
			t.Fatalf("down %v: %+v after %d readings", down, store.software, store.reads)
		}
	}
}
