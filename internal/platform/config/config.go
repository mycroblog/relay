// SPDX-License-Identifier: AGPL-3.0-only

// Package config reads the settings that a process needs to start, from the environment (ADR-0013 §3).
// Settings that change while the relay runs live in the database instead, behind the admin API.
//
// Every variable is read and checked at once, and every mistake is reported together. A variable with the
// prefix RELAY_ that this package does not know is a mistake too: it is most likely a typo.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Prefix starts the name of every variable of the relay.
const Prefix = "RELAY_"

// Role is a part of the relay that a process can take (ADR-0001 §3).
type Role string

// The roles.
const (
	RoleIntake   Role = "intake"   // the ActivityPub entrance: inbox, actor, WebFinger, nodeinfo
	RoleDelivery Role = "delivery" // delivery workers and the patrol
	RoleAdmin    Role = "admin"    // the admin API, the admin screens and the public page
)

// Roles are every role in a fixed order.
var Roles = []Role{RoleIntake, RoleDelivery, RoleAdmin}

// Database is a kind of state database (ADR-0003).
type Database string

// The databases.
const (
	SQLite   Database = "sqlite"
	Postgres Database = "postgres"
)

// KeySource is where the relay's private key is read from (ADR-0005 §6).
type KeySource string

// The key sources.
const (
	KeyFile      KeySource = "file"
	KeyEnv       KeySource = "env"
	KeyGCPSecret KeySource = "gcp-secret-manager" //nolint:gosec // G101: the name of a source, not a credential
	KeyAWSSecret KeySource = "aws-secrets-manager"
)

// Config is the settings of one process.
type Config struct {
	// Host is the public host name of the relay. It is part of the actor's URI, so the database keeps the
	// first one and the relay refuses to start with another (ADR-0013 §3).
	Host string
	// Roles are the roles this process takes.
	Roles []Role
	// Listen is the address of the public HTTP server.
	Listen string

	Database    Database
	DatabaseURL string // a PostgreSQL connection string, or the path of the SQLite file

	Key Key

	// AdminEnroll issues a one-time URL at the start, with which someone who reads the log becomes an operator
	// (ADR-0009 §2).
	AdminEnroll bool
	// OIDC is the operators' OIDC provider; its Issuer is empty when none is set (ADR-0009 §2).
	OIDC OIDC
	// Contact is how to reach the operator, for the public page; empty for none (ADR-0009 §7).
	Contact string

	// AllowPrivateNetworks lets outbound HTTP reach any address and port, for tests only (ADR-0012 §2).
	AllowPrivateNetworks bool

	// ShutdownTimeout is how long a process may take to stop after the signal (ADR-0013 §2).
	ShutdownTimeout time.Duration

	LogLevel string // debug, info, warn, error
}

// OIDC names an OIDC provider and the relay's client there.
type OIDC struct{ Issuer, ClientID, ClientSecret string }

// Key tells where the private keys of the relay's actor are: one or more PEM blocks, the first the key in use and
// the rest older keys kept while the relay changes keys (ADR-0005 §5, §6).
type Key struct {
	Source KeySource
	// File is the path of a PEM file, for KeyFile.
	File string
	// PEM is the key itself, for KeyEnv.
	PEM string
	// Secret names the secret, for the secret managers: projects/P/secrets/S/versions/V, or an ARN or name.
	Secret string
	// Wrapped is the key encrypted by a key management service, for KeyEnv: what `relay keys wrap` writes. A
	// file or a secret holds the same itself when WrapKey is set.
	Wrapped string
	// WrapKey names the key that unwraps it: projects/P/locations/L/keyRings/R/cryptoKeys/K of Cloud KMS, or an ARN
	// or alias/NAME of AWS KMS. Empty when the key is not wrapped.
	WrapKey string
}

// ActorURI is the URI of the relay's actor. The keys are named after it.
func (c *Config) ActorURI() string { return "https://" + c.Host + "/actor" }

// Has tells whether the process takes the role.
func (c *Config) Has(r Role) bool { return slices.Contains(c.Roles, r) }

// variable is one setting: its name without the prefix, and how to read it.
type variable struct {
	name     string
	required bool
	def      string
	read     func(c *Config, v string) error
}

var variables = []variable{
	{name: "HOST", required: true, read: func(c *Config, v string) error {
		h := strings.ToLower(v)
		if h != v || strings.ContainsAny(h, "/:@ ") || net.ParseIP(h) != nil || !strings.Contains(h, ".") {
			return errors.New("must be a lowercase DNS name without a scheme, port or path")
		}
		c.Host = h
		return nil
	}},
	{name: "ROLES", def: "all", read: func(c *Config, v string) error {
		if v == "all" {
			c.Roles = slices.Clone(Roles)
			return nil
		}
		for p := range strings.SplitSeq(v, ",") {
			r := Role(strings.TrimSpace(p))
			if !slices.Contains(Roles, r) {
				return fmt.Errorf("unknown role %q; the roles are all, %s", r, joinRoles())
			}
			if !slices.Contains(c.Roles, r) {
				c.Roles = append(c.Roles, r)
			}
		}
		return nil
	}},
	{name: "LISTEN", def: ":8080", read: func(c *Config, v string) error {
		if _, _, err := net.SplitHostPort(v); err != nil {
			return err
		}
		c.Listen = v
		return nil
	}},
	{name: "DATABASE", required: true, read: func(c *Config, v string) error {
		switch Database(v) {
		case SQLite, Postgres:
			c.Database = Database(v)
			return nil
		}
		return fmt.Errorf("must be %s or %s", SQLite, Postgres)
	}},
	{name: "DATABASE_URL", required: true, read: func(c *Config, v string) error {
		c.DatabaseURL = v
		return nil
	}},
	{name: "KEY_SOURCE", def: string(KeyFile), read: func(c *Config, v string) error {
		switch KeySource(v) {
		case KeyFile, KeyEnv, KeyGCPSecret, KeyAWSSecret:
			c.Key.Source = KeySource(v)
			return nil
		}
		return fmt.Errorf("must be one of %s, %s, %s, %s", KeyFile, KeyEnv, KeyGCPSecret, KeyAWSSecret)
	}},
	{name: "KEY_FILE", read: func(c *Config, v string) error { c.Key.File = v; return nil }},
	{name: "KEY_PEM", read: func(c *Config, v string) error { c.Key.PEM = v; return nil }},
	{name: "KEY_SECRET", read: func(c *Config, v string) error { c.Key.Secret = v; return nil }},
	{name: "KEY_WRAPPED", read: func(c *Config, v string) error {
		for l := range strings.FieldsSeq(v) {
			if _, err := base64.StdEncoding.DecodeString(l); err != nil {
				return err
			}
		}
		c.Key.Wrapped = v
		return nil
	}},
	{name: "KEY_WRAP_KEY", read: func(c *Config, v string) error {
		c.Key.WrapKey = v
		return CheckWrapKey(v)
	}},
	{name: "ADMIN_ENROLL", def: "false", read: func(c *Config, v string) (err error) {
		c.AdminEnroll, err = strconv.ParseBool(v)
		return err
	}},
	{name: "OIDC_ISSUER", read: func(c *Config, v string) error {
		if u, err := url.Parse(v); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("must be the URL of the issuer")
		}
		c.OIDC.Issuer = v
		return nil
	}},
	{name: "OIDC_CLIENT_ID", read: func(c *Config, v string) error { c.OIDC.ClientID = v; return nil }},
	{name: "OIDC_CLIENT_SECRET", read: func(c *Config, v string) error { c.OIDC.ClientSecret = v; return nil }},
	{name: "CONTACT", read: func(c *Config, v string) error { c.Contact = strings.TrimSpace(v); return nil }},
	// The command line's settings (relay admin) may be in the same environment; a server does not use them.
	{name: "ADMIN_URL", read: func(*Config, string) error { return nil }},
	{name: "ADMIN_TOKEN", read: func(*Config, string) error { return nil }},
	{name: "ALLOW_PRIVATE_NETWORKS", def: "false", read: func(c *Config, v string) (err error) {
		c.AllowPrivateNetworks, err = strconv.ParseBool(v)
		return err
	}},
	{name: "SHUTDOWN_TIMEOUT", def: "25s", read: func(c *Config, v string) (err error) {
		c.ShutdownTimeout, err = time.ParseDuration(v)
		if err == nil && c.ShutdownTimeout <= 0 {
			err = errors.New("must be positive")
		}
		return err
	}},
	{name: "LOG_LEVEL", def: "info", read: func(c *Config, v string) error {
		if !slices.Contains([]string{"debug", "info", "warn", "error"}, v) {
			return errors.New("must be debug, info, warn or error")
		}
		c.LogLevel = v
		return nil
	}},
}

// CheckWrapKey checks the name of a key of a key management service.
func CheckWrapKey(v string) error {
	if strings.HasPrefix(v, "projects/") && strings.Contains(v, "/cryptoKeys/") ||
		strings.HasPrefix(v, "arn:") && strings.Contains(v, ":kms:") || strings.HasPrefix(v, "alias/") {
		return nil
	}
	return errors.New("must be projects/P/locations/L/keyRings/R/cryptoKeys/K of Cloud KMS, or an ARN or alias/NAME of AWS KMS")
}

func joinRoles() string {
	s := make([]string, len(Roles))
	for i, r := range Roles {
		s[i] = string(r)
	}
	return strings.Join(s, ", ")
}

// Error is every mistake in the settings.
type Error struct{ Problems []string }

func (e *Error) Error() string {
	return "the settings have " + strconv.Itoa(len(e.Problems)) + " problem(s):\n  " + strings.Join(e.Problems, "\n  ")
}

// Load reads the settings from environ, a list of NAME=value like os.Environ.
func Load(environ []string) (*Config, error) {
	values := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, Prefix) {
			values[strings.TrimPrefix(k, Prefix)] = v
		}
	}
	var problems []string
	c := &Config{}
	known := map[string]bool{}
	for _, va := range variables {
		known[va.name] = true
		v, ok := values[va.name]
		if !ok || v == "" {
			if va.required {
				problems = append(problems, Prefix+va.name+": required")
				continue
			}
			v = va.def
		}
		if v == "" {
			continue
		}
		if err := va.read(c, v); err != nil {
			problems = append(problems, Prefix+va.name+": "+err.Error())
		}
	}
	for _, k := range slices.Sorted(mapsKeys(values)) {
		if !known[k] {
			problems = append(problems, Prefix+k+": unknown setting")
		}
	}
	problems = append(problems, c.check()...)
	if len(problems) > 0 {
		return nil, &Error{Problems: problems}
	}
	return c, nil
}

// check finds the mistakes between settings.
func (c *Config) check() []string {
	var p []string
	k := c.Key
	need := func(ok bool, name, why string) {
		if !ok {
			p = append(p, Prefix+name+": "+why)
		}
	}
	switch k.Source {
	case KeyFile:
		need(k.File != "", "KEY_FILE", "required with "+Prefix+"KEY_SOURCE=file")
	case KeyEnv:
		need(k.PEM != "" || k.Wrapped != "", "KEY_PEM", "required with "+Prefix+"KEY_SOURCE=env, unless "+Prefix+"KEY_WRAPPED holds the key")
	case KeyGCPSecret, KeyAWSSecret:
		need(k.Secret != "", "KEY_SECRET", "required with "+Prefix+"KEY_SOURCE="+string(k.Source))
	}
	need(k.Wrapped == "" || k.WrapKey != "", "KEY_WRAP_KEY", "required with "+Prefix+"KEY_WRAPPED")
	need(k.Wrapped == "" || k.Source == KeyEnv, "KEY_WRAPPED", "only with "+Prefix+"KEY_SOURCE=env; a file or a secret holds the wrapped key itself when "+Prefix+"KEY_WRAP_KEY is set")
	need(k.Source != KeyEnv || k.WrapKey == "" || k.Wrapped != "" && k.PEM == "", "KEY_WRAPPED", "holds the key, and "+Prefix+"KEY_PEM does not, when "+Prefix+"KEY_WRAP_KEY is set")
	if o := c.OIDC; o != (OIDC{}) {
		need(o.Issuer != "", "OIDC_ISSUER", "required with the other OIDC settings")
		need(o.ClientID != "", "OIDC_CLIENT_ID", "required with "+Prefix+"OIDC_ISSUER")
	}
	if c.Database == Postgres && c.DatabaseURL != "" {
		if u, err := url.Parse(c.DatabaseURL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
			p = append(p, Prefix+"DATABASE_URL: must be a postgres:// URL with "+Prefix+"DATABASE=postgres")
		}
	}
	return p
}

func mapsKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
