// SPDX-License-Identifier: AGPL-3.0-only

// Command relay is the ActivityPub relay: one binary for every role (ADR-0001 §3).
//
//	relay serve                              run the roles of RELAY_ROLES
//	relay schema apply [-allow-destructive]  bring the database to this version's schema
//	relay broker apply                       make the resources that the relay shares in its brokers (ADR-0002 §10)
//	relay log move [-replace]                move the records to the configured log, while the relay is stopped (ADR-0002 §9)
//	relay database copy <file>               copy the state from a SQLite file to the configured PostgreSQL (ADR-0002 §9)
//	relay keys wrap <key>                    encrypt the keys in PEM of the standard input with a key of a KMS (ADR-0005 §6)
//	relay admin ...                          operate a running relay through its admin API (ADR-0009 §3)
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

	"github.com/mycroblog/relay/internal/interface/admincli"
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
  relay broker apply
  relay log move [-replace]
  relay database copy <file>
  relay keys wrap <key of a KMS> < key.pem
  relay admin <command>                     (relay admin help lists the commands)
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
	case "admin":
		return admincli.Run(ctx, args[1:], environ, stdout)
	case "broker":
		if len(args) != 2 || args[1] != "apply" {
			return errors.New(usage)
		}
		cfg, err := config.Load(environ)
		if err != nil {
			return err
		}
		return process.ApplyBrokers(ctx, cfg, observe.Logger(stderr, cfg.LogLevel))
	case "log":
		fs := flag.NewFlagSet("log move", flag.ContinueOnError)
		fs.SetOutput(stderr)
		replace := fs.Bool("replace", false, "drop the records that the configured log holds already")
		if len(args) < 2 || args[1] != "move" {
			return errors.New(usage)
		}
		if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 0 {
			return errors.New(usage)
		}
		cfg, err := config.Load(environ)
		if err != nil {
			return err
		}
		return process.MoveLog(ctx, cfg, observe.Logger(stderr, cfg.LogLevel), *replace)
	case "database":
		if len(args) != 3 || args[1] != "copy" {
			return errors.New(usage)
		}
		cfg, err := config.Load(environ)
		if err != nil {
			return err
		}
		return process.CopyDatabase(ctx, cfg, args[2], observe.Logger(stderr, cfg.LogLevel))
	case "keys":
		if len(args) != 3 || args[1] != "wrap" {
			return errors.New(usage)
		}
		in, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return err
		}
		out, err := process.WrapKeys(ctx, args[2], in)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, out)
		return err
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
