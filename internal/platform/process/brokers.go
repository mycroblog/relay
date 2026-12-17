// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/valkey-io/valkey-go"

	"github.com/mycroblog/relay/internal/adapter/aws"
	"github.com/mycroblog/relay/internal/adapter/db/dbcopy"
	"github.com/mycroblog/relay/internal/adapter/db/postgres"
	"github.com/mycroblog/relay/internal/adapter/db/sqlite"
	limitsadapter "github.com/mycroblog/relay/internal/adapter/limits"
	"github.com/mycroblog/relay/internal/adapter/pubsub"
	logadapter "github.com/mycroblog/relay/internal/adapter/recordlog"
	wakeadapter "github.com/mycroblog/relay/internal/adapter/wake"
	"github.com/mycroblog/relay/internal/app/limits"
	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/app/wake"
	"github.com/mycroblog/relay/internal/interface/push"
	"github.com/mycroblog/relay/internal/platform/config"
)

// connections are the brokers that the configuration uses. Those that it does not are nil.
type connections struct {
	nats    *nats.Conn
	natsLog *logadapter.NATS
	valkey  valkey.Client
	pubsub  *pubsub.Client
	aws     *aws.Client
	closers []func()
}

// Close ends the connections, the last made first.
func (c *connections) Close() {
	for i := len(c.closers) - 1; i >= 0; i-- {
		c.closers[i]()
	}
	c.closers = nil
}

// connect reaches the brokers that the configuration uses.
func connect(ctx context.Context, b config.Brokers, log *slog.Logger) (c *connections, err error) {
	c = &connections{}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	if b.NATSURL != "" { // the log may be moved out of NATS when nothing else uses it
		if c.nats, err = connectNATS(b, log); err != nil {
			return nil, err
		}
		c.closers = append(c.closers, c.nats.Close)
		if c.natsLog, err = logadapter.NewNATS(c.nats, b.Name, b.NATSReplicas); err != nil {
			return nil, err
		}
	}
	if b.Uses(config.PartValkey) {
		o, err := valkey.ParseURL(b.ValkeyURL)
		if err != nil {
			return nil, fmt.Errorf("Valkey: %w", err) //nolint:staticcheck // ST1005: a name
		}
		if c.valkey, err = valkey.NewClient(o); err != nil {
			return nil, fmt.Errorf("Valkey: %w", err) //nolint:staticcheck // ST1005: a name
		}
		c.closers = append(c.closers, c.valkey.Close)
	}
	if b.Uses(config.PartPubSub) {
		o := pubsub.Options{Project: b.PubSubProject, Region: b.PubSubRegion, Prefix: b.Name, Inlet: b.Inlet == config.PartPubSub, Wake: b.Wake == config.PartPubSub}
		if p := b.Push; p.URL != "" {
			o.Push = &pubsub.Push{Records: p.URL + push.RecordsPath, Wake: p.URL + push.WakePath, ServiceAccount: p.ServiceAccount, Audience: p.Audience}
		}
		if c.pubsub, err = pubsub.New(ctx, o); err != nil {
			return nil, err
		}
		c.closers = append(c.closers, func() { _ = c.pubsub.Close() })
	}
	if b.Uses(config.PartAWS) {
		cfg, err := aws.Load(ctx)
		if err != nil {
			return nil, fmt.Errorf("AWS: %w", err)
		}
		c.aws = aws.New(cfg, aws.Options{Prefix: b.Name, Inlet: b.Inlet == config.PartAWS, Wake: b.Wake == config.PartAWS})
	}
	return c, nil
}

func connectNATS(b config.Brokers, log *slog.Logger) (*nats.Conn, error) {
	opts := []nats.Option{
		nats.Name("relay"), nats.MaxReconnects(-1),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { log.Warn("NATS: disconnected", "error", err) }),
		nats.ReconnectHandler(func(*nats.Conn) { log.Info("NATS: connected again") }),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { log.Warn("NATS", "error", err) }),
	}
	if b.NATSCredentials != "" {
		opts = append(opts, nats.UserCredentials(b.NATSCredentials))
	}
	c, err := nats.Connect(b.NATSURL, opts...)
	if err != nil {
		return nil, fmt.Errorf("NATS: %w", err)
	}
	return c, nil
}

// ApplyBrokers makes the resources that the relay shares in the brokers, and brings them to this version's
// configuration (ADR-0002 §10).
func ApplyBrokers(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	c, err := connect(ctx, cfg.Brokers, log)
	if err != nil {
		return err
	}
	defer c.Close()
	if cfg.Brokers.Log == config.PartNATS {
		id, err := c.natsLog.Apply(ctx)
		if err != nil {
			return fmt.Errorf("NATS: %w", err)
		}
		log.InfoContext(ctx, "the streams of the log are there", "log", id)
	}
	if c.pubsub != nil {
		if err := c.pubsub.Apply(ctx); err != nil {
			return fmt.Errorf("Pub/Sub: %w", err) //nolint:staticcheck // ST1005: a name
		}
		log.InfoContext(ctx, "the topics and subscriptions are there")
	}
	if c.aws != nil {
		if err := c.aws.Apply(ctx); err != nil {
			return fmt.Errorf("AWS: %w", err)
		}
		log.InfoContext(ctx, "the queues and the topic are there")
	}
	return nil
}

// databaseLog starts the identity of a log in the database.
const databaseLog = "database:"

// ErrLog means that the positions in the database are not of the log that the configuration names.
var ErrLog = errors.New("the configured log is not the one that the positions in the database are of; deliver what is left and " +
	"move the records with `relay log move`")

// checkLog finds the identity of the configured log, and refuses another than the database has recorded (ADR-0002
// §9).
func checkLog(ctx context.Context, cfg *config.Config, db Database, c *connections, log *slog.Logger) (string, error) {
	id := databaseLog + rand.Text()
	if cfg.Brokers.Log == config.PartNATS {
		var err error
		if id, err = c.natsLog.Check(ctx); err != nil {
			return "", fmt.Errorf("NATS: %w; `relay broker apply` makes the streams", err)
		}
		if cfg.Brokers.NATSReplicas == 1 {
			log.WarnContext(ctx, "the log in NATS has no replica: a record is safe only if the server has sync_interval: always (ADR-0002 §4)")
		}
	}
	recorded, err := db.ClaimLog(ctx, id)
	if err != nil {
		return "", err
	}
	if recorded != id && (cfg.Brokers.Log != config.PartDatabase || !strings.HasPrefix(recorded, databaseLog)) {
		return "", fmt.Errorf("%w (configured %s, recorded %s)", ErrLog, cfg.Brokers.Log, recorded)
	}
	return recorded, nil
}

// bell is the wake-ups, with what must run for them.
type bell interface {
	wake.Bell
	Run(ctx context.Context)
	Flush(ctx context.Context)
}

// localBell is the wake-ups within the process: nothing runs for them.
type localBell struct{ wakeadapter.Memory }

func (*localBell) Run(ctx context.Context) { <-ctx.Done() }
func (*localBell) Flush(context.Context)   {}

// parts are what the brokers do for the modules, as the configuration tells.
type parts struct {
	conns *connections
	// log is where the intake appends and the delivery reads.
	log recordlog.Log
	// ingester moves the records from the inlet to the log, and ingest receives them until its context ends; nil
	// without an inlet. The inlet may push instead.
	ingester *recordlog.Ingester
	ingest   func(ctx context.Context)
	bell     bell
	// presence tells that the process runs, once per role.
	presence []*limitsadapter.Divided
	limiter  limits.Limiter
	slots    limits.Slots
}

func newParts(ctx context.Context, cfg *config.Config, log *slog.Logger, db Database, s stores) (p *parts, err error) {
	b := cfg.Brokers
	conns, err := connect(ctx, b, log)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			conns.Close()
		}
	}()
	p = &parts{log: s.log, conns: conns}
	check, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if c := p.conns.pubsub; c != nil {
		if err := c.Check(check); err != nil {
			return nil, fmt.Errorf("Pub/Sub: %w; `relay broker apply` sets it right", err) //nolint:staticcheck // ST1005: a name
		}
	}
	if c := p.conns.aws; c != nil {
		if err := c.Check(check); err != nil {
			return nil, fmt.Errorf("AWS: %w; `relay broker apply` sets it right", err)
		}
	}
	identity, err := checkLog(check, cfg, db, p.conns, log)
	if err != nil {
		return nil, err
	}

	var transport wakeadapter.Transport
	switch b.Wake {
	case config.PartPostgres:
		transport = wakeadapter.Postgres{Pool: db.(pg).Pool}
	case config.PartNATS:
		transport = wakeadapter.NATS{Conn: p.conns.nats, Prefix: b.Name}
	case config.PartValkey:
		transport = wakeadapter.Valkey{Client: p.conns.valkey, Prefix: b.Name}
	case config.PartPubSub:
		t := p.conns.pubsub.NewTransport()
		p.conns.closers = append(p.conns.closers, t.Close)
		transport = t
	case config.PartAWS:
		transport = p.conns.aws.NewTransport()
	}
	p.bell = &localBell{}
	if transport != nil {
		p.bell = wakeadapter.NewRemote(transport, log)
	}

	byRole := map[config.Role]*limitsadapter.Divided{}
	for _, r := range config.Roles {
		byRole[r] = &limitsadapter.Divided{Processes: db, Role: string(r), Logger: log}
		if cfg.Has(r) {
			p.presence = append(p.presence, byRole[r])
		}
	}
	p.limiter, p.slots = byRole[config.RoleIntake], byRole[config.RoleDelivery]
	if b.Limits == config.PartValkey {
		v := limitsadapter.Valkey{Client: p.conns.valkey, Prefix: b.Name}
		p.limiter, p.slots = v, v
	}

	switch {
	case b.Log == config.PartNATS:
		p.log = p.conns.natsLog
	case b.LogCache == config.PartValkey:
		p.log = &logadapter.Valkey{Log: s.log, Client: p.conns.valkey, Prefix: b.Name + "." + identity, Logger: log}
	}
	if b.Inlet == config.PartNone {
		return p, nil
	}
	in, ok := s.log.(recordlog.Inbound)
	if !ok {
		return nil, fmt.Errorf("process: a log of type %T takes no inlet", s.log)
	}
	if p.ingester, err = recordlog.NewIngester(in, p.took, appendBatch, log); err != nil {
		return nil, err
	}
	switch b.Inlet {
	case config.PartPubSub:
		i := p.conns.pubsub.NewInlet(p.log)
		p.conns.closers = append(p.conns.closers, i.Close)
		p.log = i
		p.ingest = func(ctx context.Context) { p.conns.pubsub.Run(ctx, p.ingester, log) }
	case config.PartAWS:
		if p.log, err = p.conns.aws.NewInlet(check, p.log, in); err != nil {
			return nil, err
		}
		p.ingest = func(ctx context.Context) { p.conns.aws.Run(ctx, p.ingester, log) }
	}
	return p, nil
}

// took tells the delivery that the log has more.
func (p *parts) took() {
	p.bell.Wake(wake.Records)
	p.bell.Wake(wake.Attributes)
}

// MoveLog moves the records from the log that the positions in the database are of to the configured one (ADR-0002
// §9). The relay must be stopped. The log that they leave is emptied at the end.
func MoveLog(ctx context.Context, cfg *config.Config, log *slog.Logger, replace bool) error {
	db, err := OpenDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := startupChecks(ctx, cfg, db); err != nil {
		return err
	}
	if err := stopped(ctx, db); err != nil {
		return err
	}
	s, err := storesOf(db)
	if err != nil {
		return err
	}
	inDatabase, ok := s.log.(recordlog.Movable)
	if !ok {
		return fmt.Errorf("process: a log of type %T cannot be moved", s.log)
	}
	c, err := connect(ctx, cfg.Brokers, log)
	if err != nil {
		return err
	}
	defer c.Close()
	toID, to := databaseLog+rand.Text(), inDatabase
	if cfg.Brokers.Log == config.PartNATS {
		if toID, err = c.natsLog.Check(ctx); err != nil {
			return fmt.Errorf("NATS: %w; `relay broker apply` makes the streams", err)
		}
		to = c.natsLog
	}
	recorded, err := db.ClaimLog(ctx, toID)
	if err != nil {
		return err
	}
	if recorded == toID || cfg.Brokers.Log == config.PartDatabase && strings.HasPrefix(recorded, databaseLog) {
		return errors.New("the records are in the configured log already")
	}
	from := inDatabase
	if !strings.HasPrefix(recorded, databaseLog) {
		if c.natsLog == nil {
			return errors.New("the records are in NATS: " + config.Prefix + "NATS_URL must still tell where")
		}
		id, err := c.natsLog.Check(ctx)
		if err != nil {
			return fmt.Errorf("NATS: %w", err)
		}
		if id != recorded {
			return fmt.Errorf("the log in NATS is %s, and the positions are of %s", id, recorded)
		}
		from = c.natsLog
	}
	n, err := recordlog.Move(ctx, from, to, replace)
	if errors.Is(err, recordlog.ErrNotEmpty) {
		return fmt.Errorf("%w; -replace drops them", err)
	}
	if err != nil {
		return err
	}
	if err := db.PutLog(ctx, toID); err != nil {
		return err
	}
	log.InfoContext(ctx, "the log was moved", "records", n, "from", recorded, "to", toID)
	// What is left behind would be held past its time (ADR-0002 §8).
	tails, err := from.Tails(ctx)
	if err != nil {
		return fmt.Errorf("the log was moved, but the one it left was not emptied: %w", err)
	}
	for p := range tails {
		if err := from.Reset(ctx, p, 0); err != nil {
			return fmt.Errorf("the log was moved, but the one it left was not emptied: %w", err)
		}
	}
	return nil
}

// CopyDatabase copies the state of the relay from a SQLite file to the configured database, which has the schema and
// nothing else (ADR-0002 §9). The relay must be stopped. The file stays as it is.
func CopyDatabase(ctx context.Context, cfg *config.Config, path string, log *slog.Logger) error {
	if cfg.Database != config.Postgres {
		return errors.New("the state is copied from SQLite to PostgreSQL: " + config.Prefix + "DATABASE must be postgres")
	}
	if _, err := os.Stat(path); err != nil { // else SQLite would make a new one
		return err
	}
	from, err := sqlite.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	if err := from.CheckSchema(ctx); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := from.ClaimHost(ctx, cfg.Host); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := stopped(ctx, from); err != nil {
		return err
	}
	to, err := postgres.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConnections)
	if err != nil {
		return err
	}
	defer to.Close()
	if err := to.CheckSchema(ctx); err != nil {
		return err
	}
	n, err := dbcopy.Copy(ctx, from, to)
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "the state was copied", "rows", n)
	return nil
}

// stopped refuses while a process of the relay runs, as far as the processes tell.
func stopped(ctx context.Context, db interface {
	CountProcesses(ctx context.Context, role string, age time.Duration) (int, error)
}) error {
	for _, r := range config.Roles {
		n, err := db.CountProcesses(ctx, string(r), limitsadapter.Age)
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%d process(es) of the relay run in the role %s, or stopped within %s: stop them first", n, r, limitsadapter.Age)
		}
	}
	return nil
}
