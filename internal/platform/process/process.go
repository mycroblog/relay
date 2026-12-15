// SPDX-License-Identifier: AGPL-3.0-only

// Package process starts and stops a relay process (ADR-0013 §2): it checks what the process depends on,
// serves the roles that the settings give it, and on the signal stops taking work, finishes what it holds and
// exits within the time the environment allows.
package process

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/platform/config"
)

// Version is the version of the program, set at build time.
var Version = "dev"

// Serve runs the process until ctx ends, then stops it.
func Serve(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	if cfg.AllowPrivateNetworks {
		log.WarnContext(ctx, "RELAY_ALLOW_PRIVATE_NETWORKS is on: outbound HTTP reaches addresses that are not public; use it for tests only")
	}
	db, err := OpenDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := startupChecks(ctx, cfg, db); err != nil {
		return err
	}
	keys, err := LoadKeys(ctx, cfg)
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "relay keys", "current", keys.Current().KeyID, "older", len(keys.Older()))
	m, err := assemble(cfg, log, db, keys)
	if err != nil {
		return err
	}
	defer m.client.Close()
	// A new key begins a change of keys; without the one before it, the relay does not start (ADR-0005 §6).
	s, err := storesOf(db)
	if err != nil {
		return err
	}
	if err := m.rotation.Start(ctx, inboxes(s.participation)); err != nil {
		return err
	}

	p := &Process{cfg: cfg, log: log, db: db}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", p.livez)
	mux.HandleFunc("GET /readyz", p.readyz)
	m.routes(cfg, mux)

	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	// The workers stop with the process: a response in flight is sent again by whoever takes its lease next.
	work, stopWork := context.WithCancel(ctx)
	var workers sync.WaitGroup
	// The delivery stops taking leases first, finishes its batches, keeps its positions and gives its leases back,
	// within the time the environment allows (NFR-REL-6).
	stopDelivery := make(chan struct{})
	var deliverers sync.WaitGroup
	if cfg.Has(config.RoleDelivery) {
		workers.Go(func() { m.responder.Run(work, m.bell.Woken(wake.Responses)) })
		workers.Go(func() { m.software.Run(work) })
		workers.Go(func() { m.patrol.Run(work) })
		workers.Go(func() { m.rotation.Run(work) })
		workers.Go(func() { m.filler.Run(work, m.bell.Woken(wake.Attributes)) })
		workers.Go(func() {
			for range m.bell.Told(wake.Participation, work.Done()) {
				m.directory.Drop()
			}
		})
		for range delivery.Rounds {
			deliverers.Go(func() { m.worker.Run(work, stopDelivery, m.bell) })
		}
		deliverers.Go(func() { m.reserver.Run(work, stopDelivery) })
	}
	if cfg.Has(config.RoleIntake) {
		workers.Go(func() { m.sweeper.Run(work) })
	}
	defer func() {
		close(stopDelivery)
		done := make(chan struct{})
		go func() { deliverers.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(cfg.ShutdownTimeout):
			log.WarnContext(ctx, "the delivery did not finish in time: what was in flight is sent again")
		}
		stopWork()
		deliverers.Wait()
		workers.Wait()
	}()
	if cfg.Has(config.RoleAdmin) && cfg.AdminEnroll {
		u, err := m.admin.Enrollment(ctx)
		if err != nil {
			return fmt.Errorf("the enrollment: %w", err)
		}
		// The one place where the URL is shown: whoever reads the log runs the server (ADR-0009 §2).
		log.WarnContext(ctx, "RELAY_ADMIN_ENROLL is on: open the URL within an hour to become an operator; it works once. Unset the variable after that",
			"url", u)
	}
	p.ready.Store(true)
	log.InfoContext(ctx, "relay started", "version", Version, "host", cfg.Host, "roles", cfg.Roles, "listen", l.Addr().String(), "database", cfg.Database)

	select {
	case err := <-served:
		return fmt.Errorf("the HTTP server stopped: %w", err)
	case <-ctx.Done():
	}
	// Stop being chosen for new requests first, then let the ones in flight end.
	p.ready.Store(false)
	log.InfoContext(ctx, "relay stopping", "timeout", cfg.ShutdownTimeout.String())
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(stop); err != nil {
		return fmt.Errorf("stopping the HTTP server: %w", err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.InfoContext(ctx, "relay stopped")
	return nil
}

// startupChecks refuses to start without the database, on a schema of another version, or with another host.
func startupChecks(ctx context.Context, cfg *config.Config, db Database) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := db.Ping(ctx); err != nil {
		return fmt.Errorf("the database does not answer: %w", err)
	}
	if err := db.CheckSchema(ctx); err != nil {
		return err
	}
	return db.ClaimHost(ctx, cfg.Host)
}

// Process is a running process.
type Process struct {
	cfg   *config.Config
	log   *slog.Logger
	db    Database
	ready atomic.Bool
}

// livez answers while the process runs: a failure means it should be restarted.
func (p *Process) livez(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("ok\n"))
}

// readyz answers whether the process takes requests now: it has started, is not stopping, and reaches its
// database.
func (p *Process) readyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !p.ready.Load() {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := p.db.Ping(ctx); err != nil {
		p.log.WarnContext(ctx, "readiness: the database does not answer", "error", err)
		http.Error(w, "the database does not answer", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}
