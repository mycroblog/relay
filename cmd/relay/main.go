// SPDX-License-Identifier: AGPL-3.0-only

// Command relay is the ActivityPub relay: one binary for every role (ADR-0001 §3).
//
//	relay serve                              run the roles of RELAY_ROLES
//	relay schema apply [-allow-destructive]  bring the database to this version's schema
//	relay keys end-rotation                  end a change of the relay's key (ADR-0005 §5)
//	relay version                            print the version
//
// The settings come from the environment; see internal/platform/config.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/mycroblog/relay/internal/platform/config"
	"github.com/mycroblog/relay/internal/platform/observe"
	"github.com/mycroblog/relay/internal/platform/process"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "relay:", err)
		os.Exit(1)
	}
}

const usage = `usage:
  relay serve
  relay schema apply [-allow-destructive]
  relay keys end-rotation
  relay version`

func run(ctx context.Context, args, environ []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "version":
		_, err := fmt.Fprintln(stdout, process.Version)
		return err
	case "serve":
		if len(args) != 1 {
			return errors.New(usage)
		}
		cfg, err := config.Load(environ)
		if err != nil {
			return err
		}
		log := observe.Logger(stderr, cfg.LogLevel)
		tel, err := observe.Start(ctx, process.Version)
		if err != nil {
			return err
		}
		defer func() { _ = tel.Shutdown(context.WithoutCancel(ctx)) }()
		return process.Serve(ctx, cfg, log)
	case "keys":
		if len(args) != 2 || args[1] != "end-rotation" {
			return errors.New(usage)
		}
		cfg, err := config.Load(environ)
		if err != nil {
			return err
		}
		return process.EndRotation(ctx, cfg, observe.Logger(stderr, cfg.LogLevel))
	case "schema":
		fs := flag.NewFlagSet("schema apply", flag.ContinueOnError)
		fs.SetOutput(stderr)
		destructive := fs.Bool("allow-destructive", false, "apply changes that lose data, once no running program uses what they drop")
		if len(args) < 2 || args[1] != "apply" {
			return errors.New(usage)
		}
		if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 0 {
			return errors.New(usage)
		}
		cfg, err := config.Load(environ)
		if err != nil {
			return err
		}
		log := observe.Logger(stderr, cfg.LogLevel)
		db, err := process.OpenDatabase(ctx, cfg)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		if err := db.ApplySchema(ctx, log, *destructive); err != nil {
			return err
		}
		log.InfoContext(ctx, "schema applied")
		return nil
	}
	return errors.New(usage)
}
