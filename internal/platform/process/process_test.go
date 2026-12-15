// SPDX-License-Identifier: AGPL-3.0-only

package process_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/platform/config"
	"github.com/mycroblog/relay/internal/platform/process"
)

// buffer is a log that the test reads while the process writes it.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *buffer) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// TestServe starts a process with every role, asks each entrance, and stops it: it must end within its time.
func TestServe(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	cfg, err := config.Load([]string{"RELAY_HOST=relay.example", "RELAY_DATABASE=sqlite", "RELAY_DATABASE_URL=" + filepath.Join(t.TempDir(), "relay.db"),
		"RELAY_KEY_SOURCE=env", "RELAY_KEY_PEM=" + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"RELAY_LISTEN=" + addr, "RELAY_ADMIN_ENROLL=true", "RELAY_CONTACT=operator@relay.example", "RELAY_SHUTDOWN_TIMEOUT=5s"})
	if err != nil {
		t.Fatal(err)
	}
	out := &buffer{}
	log := slog.New(slog.NewTextHandler(out, nil))
	db, err := process.OpenDatabase(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ApplySchema(t.Context(), log, false); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- process.Serve(ctx, cfg, log) }()
	get := func(path string) (int, string) {
		res, err := http.Get("http://" + addr + path)
		if err != nil {
			return 0, ""
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if s, _ := get("/readyz"); s == http.StatusOK {
			break
		}
		select {
		case err := <-served:
			t.Fatalf("stopped: %v\n%s", err, out)
		default:
		}
		if time.Since(start) > 20*time.Second {
			t.Fatalf("not ready\n%s", out)
		}
	}
	if s, _ := get("/actor"); s != http.StatusOK {
		t.Errorf("the actor: %d", s)
	}
	if s, b := get("/"); s != http.StatusOK || !strings.Contains(b, "mailto:operator@relay.example") {
		t.Errorf("the public page: %d %s", s, b)
	}
	if s, _ := get("/admin/api/me"); s != http.StatusUnauthorized {
		t.Errorf("the admin API without a login: %d", s)
	}
	if s, _ := get("/admin/api/unknown"); s != http.StatusNotFound {
		t.Errorf("an unknown path of the admin API: %d", s)
	}
	if n := strings.Count(out.String(), "https://relay.example/admin/enroll#relay_inv_"); n != 1 {
		t.Errorf("the enrollment URL was logged %d times", n)
	}

	stop()
	select {
	case err := <-served:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the process did not stop")
	}
}
