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

	"github.com/mycroblog/relay/internal/adapter/googletoken"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/interface/push"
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
	s, err := storesOf(db)
	if err != nil {
		return err
	}
	parts, err := newParts(ctx, cfg, log, db, s)
	if err != nil {
		return err
	}
	defer parts.conns.Close()
	m, err := assemble(cfg, log, s, keys, parts)
	if err != nil {
		return err
	}
	defer m.client.Close()
	// A new key begins a change of keys; without the one before it, the relay does not start (ADR-0005 §6).
	if err := m.rotation.Start(ctx, inboxes(s.participation)); err != nil {
		return err
	}

	p := &Process{cfg: cfg, log: log, db: db}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", p.livez)
	mux.HandleFunc("GET /readyz", p.readyz)
	m.routes(cfg, mux)
	// Where requests start the delivery, nothing runs beside them (ADR-0013 §1).
	pushed := cfg.Brokers.Push.URL != ""
	var handler http.Handler = mux
	if pushed {
		if handler, err = p.push(ctx, m, parts, mux); err != nil {
			return err
		}
		defer func() {
			for _, d := range parts.presence {
				d.Leave(ctx)
			}
		}()
	}

	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           handler,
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
	// ctx ends with the signal, so that what the delivery needs to finish must not come from it.
	stopDelivery := make(chan struct{})
	endDelivery := sync.OnceFunc(func() { close(stopDelivery) })
	delivering, cutDelivery := context.WithCancel(context.WithoutCancel(ctx))
	var deliverers sync.WaitGroup
	if !pushed {
		workers.Go(func() { parts.bell.Run(work) })
		for _, d := range parts.presence {
			workers.Go(func() { d.Run(work) })
		}
	}
	if cfg.Has(config.RoleDelivery) && !pushed {
		if parts.ingest != nil {
			workers.Go(func() { parts.ingest(work) })
		}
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
		deliverers.Go(func() { m.worker.Run(delivering, stopDelivery, m.bell) })
		deliverers.Go(func() { m.reserver.Run(delivering, stopDelivery) })
	}
	if cfg.Has(config.RoleIntake) && !pushed {
		workers.Go(func() { m.sweeper.Run(work) })
	}
	var stopping time.Time // when the process was told to stop
	defer func() {
		endDelivery()
		done := make(chan struct{})
		go func() { deliverers.Wait(); close(done) }()
		left := cfg.ShutdownTimeout
		if !stopping.IsZero() {
			left -= time.Since(stopping)
		}
		select {
		case <-done:
		case <-time.After(left):
			log.WarnContext(ctx, "the delivery did not finish in time: what was in flight is sent again")
		}
		cutDelivery()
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
	log.InfoContext(ctx, "relay started", "version", Version, "host", cfg.Host, "roles", cfg.Roles, "listen", l.Addr().String(), "database", cfg.Database, "log", cfg.Brokers.Log, "inlet", cfg.Brokers.Inlet, "wake", cfg.Brokers.Wake)

	select {
	case err := <-served:
		return fmt.Errorf("the HTTP server stopped: %w", err)
	case <-ctx.Done():
	}
	// Stop being chosen for new requests first, then let the ones in flight end, and the delivery beside them.
	stopping = time.Now()
	p.ready.Store(false)
	endDelivery()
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

// verifyForTests takes the place of the check of Google's tokens, in the tests of this package only.
var verifyForTests func(ctx context.Context, token string) error

// push makes the handler of a process that works only while it answers requests: the entrance that starts the
// delivery, and around every entrance, the wake-ups and the word that the process runs, before the answer ends.
func (p *Process) push(ctx context.Context, m *modules, parts *parts, mux *http.ServeMux) (http.Handler, error) {
	if p.cfg.Has(config.RoleDelivery) {
		v, err := googletoken.New(ctx, p.cfg.Brokers.Push.Audience, p.cfg.Brokers.Push.ServiceAccount)
		if err != nil {
			return nil, err
		}
		verify := v.Verify
		if verifyForTests != nil {
			verify = verifyForTests
		}
		work := &pass{m: m, wake: func() { parts.bell.Wake(wake.Records) }, stop: ctx.Done()}
		h := &push.Handler{Verify: verify, Work: work.work, Patrol: work.patrol, Log: p.log}
		if parts.ingester != nil {
			h.Record = func(ctx context.Context, a recordlog.Arrival) error {
				return parts.ingester.Ingest(ctx, []recordlog.Arrival{a})
			}
		}
		h.Register(mux)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, d := range parts.presence {
			d.Beat(r.Context())
		}
		mux.ServeHTTP(w, r)
		parts.bell.Flush(context.WithoutCancel(r.Context()))
	}), nil
}
