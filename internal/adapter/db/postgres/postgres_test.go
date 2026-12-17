// SPDX-License-Identifier: AGPL-3.0-only

package postgres_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/adapter/db/postgres"
)

// TestOpenMaxConnections connects to nothing: the pool connects when it is used.
func TestOpenMaxConnections(t *testing.T) {
	for _, c := range []struct {
		url         string
		limit, want int32
	}{
		{"postgres://127.0.0.1:1/relay", 0, 16},
		{"postgres://127.0.0.1:1/relay", 40, 40},
		{"postgres://127.0.0.1:1/relay?pool_max_conns=5", 0, 5},
	} {
		db, err := postgres.Open(t.Context(), c.url, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		if got := db.Pool.Config().MaxConns; got != c.want {
			t.Errorf("%+v: got %d", c, got)
		}
		db.Close()
	}
}
