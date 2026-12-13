// SPDX-License-Identifier: AGPL-3.0-only

// Package dbcheck holds what both database adapters decide in the same way when a process starts or applies
// the schema.
package dbcheck

import (
	"errors"
	"fmt"

	"github.com/mycroblog/schemycro"

	"github.com/mycroblog/relay/schema"
)

// ErrSchema is wrapped by every error that `relay schema apply` resolves.
var ErrSchema = errors.New("the database schema does not fit this program")

// Version decides whether a program may run on a database whose schema has the version: its own, or the next
// one, which only adds what the program can ignore (ADR-0003 §5). found is false when no version is recorded.
func Version(v int64, found bool) error {
	switch {
	case !found:
		return fmt.Errorf("%w: it has none; run `relay schema apply`", ErrSchema)
	case v == schema.Version || v == schema.Version+1:
		return nil
	case v < schema.Version:
		return fmt.Errorf("%w: it is version %d and this program needs %d; run `relay schema apply`", ErrSchema, v, schema.Version)
	}
	return fmt.Errorf("%w: it is version %d, newer than this program (%d) can run on", ErrSchema, v, schema.Version)
}

// ErrHost is returned when the relay starts with another host than the one recorded.
var ErrHost = errors.New("the public host name differs from the one the relay first started with")

// Host compares the configured host with the recorded one (ADR-0013 §3).
func Host(configured, recorded string) error {
	if configured != recorded {
		return fmt.Errorf("%w: %s was recorded, %s is configured; the actor's URI would change for every participant", ErrHost, recorded, configured)
	}
	return nil
}

// Plan checks the changes of a plan before it is applied. Destructive changes lose data; they go through only
// when the operator allows them (ADR-0003 §5: a column or table goes in the release after the one that stopped
// using it).
func Plan(p *schemycro.Plan, allowDestructive bool) error {
	var refused []string
	for _, c := range p.Changes {
		if c.Destructive() && !allowDestructive {
			refused = append(refused, c.String())
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("%w: the plan loses data (%v); pass --allow-destructive once no running program uses it", ErrSchema, refused)
	}
	return nil
}
