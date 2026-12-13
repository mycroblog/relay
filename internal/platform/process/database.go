// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"log/slog"

	"github.com/mycroblog/relay/internal/adapter/db/postgres"
	"github.com/mycroblog/relay/internal/adapter/db/sqlite"
	"github.com/mycroblog/relay/internal/platform/config"
)

// Database is what the process itself needs of the state database. The modules reach it through their own
// repositories.
type Database interface {
	Ping(ctx context.Context) error
	CheckSchema(ctx context.Context) error
	ClaimHost(ctx context.Context, host string) error
	ApplySchema(ctx context.Context, log *slog.Logger, allowDestructive bool) error
	Close() error
}

type pg struct{ *postgres.DB }

func (p pg) Close() error { p.DB.Close(); return nil }

// OpenDatabase opens the database that cfg names.
func OpenDatabase(ctx context.Context, cfg *config.Config) (Database, error) {
	if cfg.Database == config.Postgres {
		db, err := postgres.Open(ctx, cfg.DatabaseURL)
		if err != nil {
			return nil, err
		}
		return pg{db}, nil
	}
	return sqlite.Open(cfg.DatabaseURL)
}
