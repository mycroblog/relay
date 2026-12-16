// SPDX-License-Identifier: AGPL-3.0-only

package keysource_test

import (
	"context"
	"os"
	"testing"

	"github.com/mycroblog/relay/internal/adapter/keysource"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// TestReal reads a secret of the caller's own and wraps with a key of their own, for those that `task cloud` names
// (ADR-0010 §3; test/cloud/README.md).
func TestReal(t *testing.T) {
	for name, read := range map[string]func(context.Context, string) ([]byte, error){
		"RELAY_CLOUD_GCP_SECRET": func(ctx context.Context, name string) ([]byte, error) { return keysource.GCPSecret(ctx, name) },
		"RELAY_CLOUD_AWS_SECRET": keysource.AWSSecret,
	} {
		t.Run(name, func(t *testing.T) {
			secret := os.Getenv(name)
			if secret == "" {
				t.Skip(name + " is not set")
			}
			pem, err := read(t.Context(), secret)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := signature.ParsePrivateKeysPEM(pem); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, name := range []string{"RELAY_CLOUD_GCP_KMS_KEY", "RELAY_CLOUD_AWS_KMS_KEY"} {
		t.Run(name, func(t *testing.T) {
			key := os.Getenv(name)
			if key == "" {
				t.Skip(name + " is not set")
			}
			w, err := keysource.NewWrapper(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = w.Close() }()
			wraps(t, w)
		})
	}
}
