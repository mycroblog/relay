// SPDX-License-Identifier: AGPL-3.0-only

// Command lab runs the relay's own binary in containers, breaks what it stands on, loads it, and tells whether it
// kept its promises (ADR-0010 §2, §5; test/lab/README.md).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/mycroblog/relay/test/lab/sink"
)

const usage = "usage: lab chaos [flags] | lab load [flags] | lab sink"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "lab:", err)
		os.Exit(1) //nolint:gocritic // exitAfterDefer: the process ends
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "chaos":
		return chaos(ctx, args[1:])
	case "load":
		return load(ctx, args[1:])
	case "sink":
		return runSink(ctx)
	}
	return errors.New(usage)
}

// runSink is what the sink's container runs. LAB_PROXIES are the proxies: port=host:port, separated by commas.
func runSink(ctx context.Context) error {
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	ips, err := (&net.Resolver{}).LookupIP(ctx, "ip4", host)
	if err != nil {
		return err
	}
	s, err := sink.New(ips[0], os.Getenv("LAB_KEEP") == "true")
	if err != nil {
		return err
	}
	proxies := map[string]string{}
	for p := range strings.SplitSeq(os.Getenv("LAB_PROXIES"), ",") {
		if listen, to, ok := strings.Cut(p, "="); ok {
			proxies[listen] = to
		}
	}
	return s.Serve(ctx, "/lab", proxies)
}
