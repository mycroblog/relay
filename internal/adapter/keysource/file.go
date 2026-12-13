// SPDX-License-Identifier: AGPL-3.0-only

// Package keysource reads the relay's private keys from where the operator keeps them (ADR-0005 §6).
package keysource

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// maxPEM bounds what is read: a 2048-bit RSA key in PEM is under 2 KiB, and a few are kept while keys change.
const maxPEM = 64 << 10

// File reads the keys from a PEM file.
func File(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("keysource: no file")
	}
	f, err := os.Open(path) //nolint:gosec // G304: the operator names the file
	if err != nil {
		return nil, fmt.Errorf("keysource: %w", err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxPEM+1))
	if err != nil {
		return nil, fmt.Errorf("keysource: %w", err)
	}
	if len(b) > maxPEM {
		return nil, fmt.Errorf("keysource: %s is larger than %d bytes", path, maxPEM)
	}
	return b, nil
}
