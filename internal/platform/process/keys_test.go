// SPDX-License-Identifier: AGPL-3.0-only

package process_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/platform/config"
	"github.com/mycroblog/relay/internal/platform/process"
)

func keyPEM(t *testing.T) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestLoadKeys(t *testing.T) {
	current, older := keyPEM(t), keyPEM(t)
	path := filepath.Join(t.TempDir(), "relay.pem")
	if err := os.WriteFile(path, []byte(current+older), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Host: "relay.example", Key: config.Key{Source: config.KeyFile, File: path}}
	keys, err := process.LoadKeys(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(keys.Current().KeyID, "https://relay.example/actor#key-") || len(keys.Older()) != 1 {
		t.Errorf("%s %d", keys.Current().KeyID, len(keys.Older()))
	}
	env := &config.Config{Host: "relay.example", Key: config.Key{Source: config.KeyEnv, PEM: current}}
	keys2, err := process.LoadKeys(t.Context(), env)
	if err != nil || keys2.Current().KeyID != keys.Current().KeyID {
		t.Errorf("the same key from the environment: %v", err)
	}
	for name, c := range map[string]config.Key{
		"no file": {Source: config.KeyFile, File: filepath.Join(t.TempDir(), "none.pem")},
		"empty":   {Source: config.KeyEnv, PEM: ""},
		"not PEM": {Source: config.KeyEnv, PEM: "secret"},
	} {
		if _, err := process.LoadKeys(t.Context(), &config.Config{Host: "relay.example", Key: c}); !errors.Is(err, process.ErrNoKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
