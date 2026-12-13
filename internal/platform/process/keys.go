// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/mycroblog/relay/internal/adapter/keysource"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/signature"
	"github.com/mycroblog/relay/internal/platform/config"
)

// ErrNoKey means that the relay's key cannot be read. The relay does not start without it, and never makes one by
// itself (ADR-0005 §6).
var ErrNoKey = errors.New("the relay's key cannot be read")

// LoadKeys reads the relay's keys from where the configuration says.
func LoadKeys(_ context.Context, cfg *config.Config) (signature.RelayKeys, error) {
	var raw []byte
	var err error
	switch k := cfg.Key; {
	case len(k.Wrapped) > 0 || k.WrapKey != "":
		err = fmt.Errorf("keys wrapped by a key management service are not available yet (phase 8)")
	case k.Source == config.KeyFile:
		raw, err = keysource.File(k.File)
	case k.Source == config.KeyEnv:
		raw = []byte(k.PEM)
	default:
		err = fmt.Errorf("the key source %s is not available yet (phase 8)", k.Source)
	}
	if err != nil {
		return signature.RelayKeys{}, fmt.Errorf("%w: %w", ErrNoKey, err)
	}
	keys, err := signature.ParsePrivateKeysPEM(raw)
	if err != nil {
		return signature.RelayKeys{}, fmt.Errorf("%w: %w", ErrNoKey, err)
	}
	return signature.NewRelayKeys(cfg.ActorURI(), keys)
}

// EndRotation ends a change of the relay's key: every participant is signed for with the key in use from now, and
// the older keys may leave the key source (ADR-0005 §5).
func EndRotation(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	db, err := OpenDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := db.CheckSchema(ctx); err != nil {
		return err
	}
	keys, err := LoadKeys(ctx, cfg)
	if err != nil {
		return err
	}
	s, err := storesOf(db)
	if err != nil {
		return err
	}
	r := &appsig.Rotation{Store: s.rotation, Keys: func() signature.RelayKeys { return keys }, Logger: log}
	if err := r.End(ctx); err != nil {
		return err
	}
	log.InfoContext(ctx, "the change of keys ended", "key", keys.Current().KeyID)
	return nil
}
