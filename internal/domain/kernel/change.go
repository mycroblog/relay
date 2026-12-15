// SPDX-License-Identifier: AGPL-3.0-only

package kernel

import (
	"context"
	"encoding/json"
	"time"
)

// Who is who asked for a change through the admin API (ADR-0009 §6), as the administration module names them.
type Who struct {
	Kind string `json:"kind"` // WhoOperator, WhoAdmin or WhoToken
	ID   string `json:"id"`
	Name string `json:"name"`
}

// The kinds of Who.
const (
	WhoOperator = "operator" // an operator in a session
	WhoAdmin    = "admin"    // a participant's administrator in a session
	WhoToken    = "token"    // an API token, named by the operator who issued it
	WhoServer   = "server"   // whoever runs the server, through its startup settings
)

// Asked is a change that someone asked for: who, and what, by a name of the module that does it.
type Asked struct {
	Who    Who
	Action string
}

type askedKey struct{}

// By marks the context as that of a request of who. The modules record the changes made under it.
func By(ctx context.Context, who Who) context.Context {
	return context.WithValue(ctx, askedKey{}, Asked{Who: who})
}

// Doing names the change that a module makes under the context, when someone asked for it.
func Doing(ctx context.Context, action string) context.Context {
	a, ok := ctx.Value(askedKey{}).(Asked)
	if !ok {
		return ctx
	}
	a.Action = action
	return context.WithValue(ctx, askedKey{}, a)
}

// AskedOf returns the change asked for under the context; ok is false when no one asked, as for what the relay
// changes on its own, or when the module did not name it.
func AskedOf(ctx context.Context) (a Asked, ok bool) {
	a, ok = ctx.Value(askedKey{}).(Asked)
	return a, ok && a.Action != ""
}

// Change is a change that the module keeping the data recorded with it, in the same transaction (ADR-0009 §6).
type Change struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Module string          `json:"module"`
	Who    Who             `json:"who"`
	Action string          `json:"action"`
	Target string          `json:"target"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}

// Until bounds a page of changes, newest first: those strictly before (At, ID) of a module.
type Until struct {
	At time.Time
	ID int64
}

// Changes asks a module for a page of its changes.
type Changes struct {
	Target string // empty for all
	Until  Until  // zero for the newest
	Limit  int
}

// Marshal is the JSON of a value before or after a change, or nil for none, a nil pointer included.
func Marshal(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return nil
	}
	return b
}
