// SPDX-License-Identifier: AGPL-3.0-only

package db_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/mycroblog/relay/internal/adapter/db/dbcheck"
	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
)

// store is what a process does with its database when it starts.
type store interface {
	CheckSchema(ctx context.Context) error
	ClaimHost(ctx context.Context, host string) error
	ApplySchema(ctx context.Context, log *slog.Logger, allowDestructive bool) error
	Ping(ctx context.Context) error
}

func eachDialect(t *testing.T, test func(t *testing.T, s store)) {
	t.Run("sqlite", func(t *testing.T) { t.Parallel(); test(t, dbtest.SQLite(t)) })
	t.Run("postgres", func(t *testing.T) { t.Parallel(); test(t, dbtest.Postgres(t)) })
}

func TestSchemaAndHost(t *testing.T) {
	eachDialect(t, func(t *testing.T, s store) {
		ctx := t.Context()
		if err := s.Ping(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckSchema(ctx); !errors.Is(err, dbcheck.ErrSchema) {
			t.Fatalf("an empty database: %v", err)
		}
		for range 2 { // applying again changes nothing
			if err := s.ApplySchema(ctx, dbtest.Logger(t), false); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.CheckSchema(ctx); err != nil {
			t.Fatal(err)
		}
		for _, host := range []string{"relay.example", "relay.example"} {
			if err := s.ClaimHost(ctx, host); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.ClaimHost(ctx, "other.example"); !errors.Is(err, dbcheck.ErrHost) {
			t.Fatalf("another host: %v", err)
		}
	})
}
