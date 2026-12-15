// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"errors"
	"fmt"

	"github.com/mycroblog/relay/internal/adapter/keysource"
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
