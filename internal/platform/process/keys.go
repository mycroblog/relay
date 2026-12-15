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
func LoadKeys(ctx context.Context, cfg *config.Config) (signature.RelayKeys, error) {
	raw, err := readKeys(ctx, cfg.Key)
	if err != nil {
		return signature.RelayKeys{}, fmt.Errorf("%w: %w", ErrNoKey, err)
	}
	keys, err := signature.ParsePrivateKeysPEM(raw)
	if err != nil {
		return signature.RelayKeys{}, fmt.Errorf("%w: %w", ErrNoKey, err)
	}
	return signature.NewRelayKeys(cfg.ActorURI(), keys)
}

func readKeys(ctx context.Context, k config.Key) (raw []byte, err error) {
	switch k.Source {
	case config.KeyFile:
		raw, err = keysource.File(k.File)
	case config.KeyEnv:
		raw = []byte(k.PEM)
		if k.WrapKey != "" {
			raw = []byte(k.Wrapped)
		}
	case config.KeyGCPSecret:
		raw, err = keysource.GCPSecret(ctx, k.Secret)
	case config.KeyAWSSecret:
		raw, err = keysource.AWSSecret(ctx, k.Secret)
	default:
		err = fmt.Errorf("the key source %q", k.Source)
	}
	if err != nil || k.WrapKey == "" {
		return raw, err
	}
	w, err := keysource.NewWrapper(ctx, k.WrapKey)
	if err != nil {
		return nil, err
	}
	defer func() { _ = w.Close() }()
	return keysource.Unwrap(ctx, w, raw)
}

// WrapKeys encrypts the keys of a PEM text with a key of a key management service: what a wrapped key source holds.
func WrapKeys(ctx context.Context, wrapKey string, pem []byte) (string, error) {
	if err := config.CheckWrapKey(wrapKey); err != nil {
		return "", err
	}
	if _, err := signature.ParsePrivateKeysPEM(pem); err != nil {
		return "", err
	}
	w, err := keysource.NewWrapper(ctx, wrapKey)
	if err != nil {
		return "", err
	}
	defer func() { _ = w.Close() }()
	return keysource.Wrap(ctx, w, pem)
}
