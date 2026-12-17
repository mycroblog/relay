// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"log/slog"
	"time"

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
	// ClaimLog and PutLog keep the identity of the log that the positions are of (ADR-0002 §9).
	ClaimLog(ctx context.Context, identity string) (string, error)
	PutLog(ctx context.Context, identity string) error
	// SeeProcess, RemoveProcess and CountProcesses keep which processes run in a role.
	SeeProcess(ctx context.Context, role, id string, age time.Duration) (int, error)
	RemoveProcess(ctx context.Context, role, id string) error
	CountProcesses(ctx context.Context, role string, age time.Duration) (int, error)
	Close() error
}

type pg struct{ *postgres.DB }

func (p pg) Close() error { p.DB.Close(); return nil }

// OpenDatabase opens the database that cfg names.
func OpenDatabase(ctx context.Context, cfg *config.Config) (Database, error) {
	if cfg.Database == config.Postgres {
		db, err := postgres.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConnections)
		if err != nil {
			return nil, err
		}
		return pg{db}, nil
	}
	return sqlite.Open(cfg.DatabaseURL)
}
