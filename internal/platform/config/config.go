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

// Part is what takes a part that the relay can hand to a broker (ADR-0002).
type Part string

// The takers of the parts.
const (
	PartNone     Part = "none"
	PartProcess  Part = "process"
	PartDatabase Part = "database"
	PartPostgres Part = "postgres"
	PartNATS     Part = "nats"
	PartValkey   Part = "valkey"
	PartPubSub   Part = "pubsub"
	PartAWS      Part = "aws"
)

// Brokers tells which brokers the relay uses, for what, and how to reach them. AWS is reached by the settings of its
// own SDK.
type Brokers struct {
	Log      Part // database or nats (ADR-0002 §4)
	LogCache Part // none or valkey (§5)
	Inlet    Part // none, pubsub or aws (§6)
	Wake     Part // process, postgres, nats, valkey, pubsub or aws (§7)
	Limits   Part // database or valkey (ADR-0004 §3)

	// Name starts the names of everything that the relay has in a broker.
	Name string

	NATSURL         string
	NATSCredentials string // the path of a credentials file; empty for none
	NATSReplicas    int
	ValkeyURL       string
	PubSubProject   string
	PubSubRegion    string

	Push Push
}

// Push opens the entrance by which requests start the delivery (ADR-0013 §1). It is closed when URL is empty.
type Push struct {
	URL            string // where the entrance is reached, without its path
	ServiceAccount string // the one whose calls are taken
	Audience       string // for which the tokens of the calls are
}

// Uses tells whether the relay uses the broker.
func (b Brokers) Uses(p Part) bool {
	return b.Log == p || b.LogCache == p || b.Inlet == p || b.Wake == p || b.Limits == p
}

// part reads a setting that names a taker.
func part(to func(c *Config) *Part, takers ...Part) func(c *Config, v string) error {
	return func(c *Config, v string) error {
		if !slices.Contains(takers, Part(v)) {
			names := make([]string, len(takers))
			for i, t := range takers {
				names[i] = string(t)
			}
			return errors.New("must be one of " + strings.Join(names, ", "))
		}
		*to(c) = Part(v)
		return nil
	}
}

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
	// DatabaseMaxConnections is how many connections of PostgreSQL the process's pool has at most; zero for the
	// default.
	DatabaseMaxConnections int32

	Key Key

	Brokers Brokers

	// AdminEnroll issues a one-time URL at the start, with which someone who reads the log becomes an operator
	// (ADR-0009 §2).
	AdminEnroll bool
	// OIDC is the operators' OIDC provider; its Issuer is empty when none is set (ADR-0009 §2).
	OIDC OIDC
	// Contact is how to reach the operator, for the public page; empty for none (ADR-0009 §7).
	Contact string

	// AllowPrivateNetworks lets outbound HTTP reach any address, for tests only (ADR-0012 §2).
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
	{name: "DATABASE_MAX_CONNECTIONS", read: func(c *Config, v string) error {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 1 {
			return errors.New("must be a whole number, 1 or more")
		}
		c.DatabaseMaxConnections = int32(n)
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
	{name: "LOG", def: string(PartDatabase), read: part(func(c *Config) *Part { return &c.Brokers.Log }, PartDatabase, PartNATS)},
	{name: "LOG_CACHE", def: string(PartNone), read: part(func(c *Config) *Part { return &c.Brokers.LogCache }, PartNone, PartValkey)},
	{name: "INLET", def: string(PartNone), read: part(func(c *Config) *Part { return &c.Brokers.Inlet }, PartNone, PartPubSub, PartAWS)},
	{name: "WAKE", read: part(func(c *Config) *Part { return &c.Brokers.Wake }, PartProcess, PartPostgres, PartNATS, PartValkey, PartPubSub, PartAWS)},
	{name: "LIMITS", def: string(PartDatabase), read: part(func(c *Config) *Part { return &c.Brokers.Limits }, PartDatabase, PartValkey)},
	{name: "BROKER_NAME", def: "relay", read: func(c *Config, v string) error {
		if len(v) > 40 || strings.Trim(v, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || v[0] < 'a' || v[0] > 'z' {
			return errors.New("must be up to 40 lowercase letters, digits and hyphens, and start with a letter")
		}
		c.Brokers.Name = v
		return nil
	}},
	{name: "NATS_URL", read: func(c *Config, v string) error { c.Brokers.NATSURL = v; return nil }},
	{name: "NATS_CREDENTIALS", read: func(c *Config, v string) error { c.Brokers.NATSCredentials = v; return nil }},
	{name: "NATS_REPLICAS", def: "3", read: func(c *Config, v string) error {
		if v != "1" && v != "3" && v != "5" {
			return errors.New("must be 1, 3 or 5")
		}
		c.Brokers.NATSReplicas = int(v[0] - '0')
		return nil
	}},
	{name: "VALKEY_URL", read: func(c *Config, v string) error {
		if u, err := url.Parse(v); err != nil || u.Host == "" && u.Scheme != "unix" {
			return errors.New("must be a URL: redis://HOST:PORT, or rediss:// for TLS")
		}
		c.Brokers.ValkeyURL = v
		return nil
	}},
	{name: "PUBSUB_PROJECT", read: func(c *Config, v string) error { c.Brokers.PubSubProject = v; return nil }},
	{name: "PUBSUB_REGION", read: func(c *Config, v string) error { c.Brokers.PubSubRegion = v; return nil }},
	{name: "PUSH_URL", read: func(c *Config, v string) error {
		if u, err := url.Parse(v); err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
			return errors.New("must be https://HOST, without a path")
		}
		c.Brokers.Push.URL = strings.TrimSuffix(v, "/")
		return nil
	}},
	{name: "PUSH_SERVICE_ACCOUNT", read: func(c *Config, v string) error { c.Brokers.Push.ServiceAccount = v; return nil }},
	{name: "PUSH_AUDIENCE", read: func(c *Config, v string) error { c.Brokers.Push.Audience = v; return nil }},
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
	b := &c.Brokers
	if b.Wake == "" {
		b.Wake = PartProcess
		if c.Database == Postgres {
			b.Wake = PartPostgres
		}
	}
	need(b.Wake != PartPostgres || c.Database == Postgres, "WAKE", "postgres only with "+Prefix+"DATABASE=postgres")
	need(b.Log == PartDatabase || b.LogCache == PartNone, "LOG_CACHE", "only with "+Prefix+"LOG=database")
	need(b.Log == PartDatabase || b.Inlet == PartNone, "INLET", "only with "+Prefix+"LOG=database: NATS takes a burst itself")
	need(!b.Uses(PartNATS) || b.NATSURL != "", "NATS_URL", "required to use NATS")
	need(!b.Uses(PartValkey) || b.ValkeyURL != "", "VALKEY_URL", "required to use Valkey")
	need(!b.Uses(PartPubSub) || b.PubSubProject != "", "PUBSUB_PROJECT", "required to use Pub/Sub")
	need(b.Inlet != PartPubSub || b.PubSubRegion != "", "PUBSUB_REGION", "required with "+Prefix+"INLET=pubsub: the order of an author's posts holds within one region")
	if p := b.Push; p != (Push{}) {
		need(p.URL != "", "PUSH_URL", "required with the other PUSH settings")
		need(p.ServiceAccount != "", "PUSH_SERVICE_ACCOUNT", "required with "+Prefix+"PUSH_URL: no other may call the entrance")
		need(b.Wake == PartPubSub, "WAKE", "must be pubsub with "+Prefix+"PUSH_URL")
		need(b.Inlet == PartNone || b.Inlet == PartPubSub, "INLET", "pubsub or none with "+Prefix+"PUSH_URL: nothing would take the records out of another")
		if p.Audience == "" {
			b.Push.Audience = p.URL
		}
	}
	if o := c.OIDC; o != (OIDC{}) {
		need(o.Issuer != "", "OIDC_ISSUER", "required with the other OIDC settings")
		need(o.ClientID != "", "OIDC_CLIENT_ID", "required with "+Prefix+"OIDC_ISSUER")
	}
	if c.DatabaseMaxConnections > 0 {
		need(c.Database == Postgres, "DATABASE_MAX_CONNECTIONS", "only with "+Prefix+"DATABASE=postgres")
		need(!strings.Contains(c.DatabaseURL, "pool_max_conns"), "DATABASE_MAX_CONNECTIONS", "not together with pool_max_conns in "+Prefix+"DATABASE_URL")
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
