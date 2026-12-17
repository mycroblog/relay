// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"database/sql"
	_ "embed" // moto.py
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	_ "modernc.org/sqlite" // the state of a relay of one process

	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/test/lab/sink"
)

// How the receivers of the test of failures answer, until the end, when all but the one that refuses are well.
const (
	wellReceivers = 12
	senders       = 4
)

var badReceivers = map[int]sink.Behavior{
	13: {Hang: true},
	14: {Status: 503},
	15: {Delay: 700},
	16: {Status: 503, Flaky: 5},
	17: {Status: 422, Every: 11}, // refuses some records for good
	18: {Status: 500, Every: 97}, // fails on some records, whatever else goes through
}

const receivers = wellReceivers + 6

// fault is something to break, and to mend after a while.
type fault struct {
	name   string
	least  time.Duration
	most   time.Duration
	break_ func(ctx context.Context) error //nolint:revive // break is a word of Go
	mend   func(ctx context.Context) error
}

// shape is a way to set the relay up.
type shape struct {
	processes int
	env       []string
	proxies   string
	before    func(ctx context.Context, s *stack) error
	faults    func(s *stack) []fault
	broker    bool // relay broker apply is needed
	// loose tells that the inlet here loses the order when a process goes, as the emulator of Pub/Sub does and the
	// service does not (task cloud checks that): the receivers are held to the order of the log.
	loose bool
}

const pgURL = "postgres://postgres:postgres@sink:15432/postgres?application_name=" //nolint:gosec // G101: of the run's own database

func (s *stack) cut(port, what string) fault {
	return fault{name: "cut off from " + what, least: time.Second, most: 12 * time.Second,
		break_: func(ctx context.Context) error { return s.call(ctx, http.MethodPost, "/cut/"+port+"/true", nil, nil) },
		mend:   func(ctx context.Context) error { return s.call(ctx, http.MethodPost, "/cut/"+port+"/false", nil, nil) }}
}

// do does something to a container. One that ended by itself, and is not back yet, is broken already.
func do(ctx context.Context, what, container string) error {
	_, err := docker(ctx, what, container)
	if err != nil && (strings.Contains(err.Error(), "is not running") || strings.Contains(err.Error(), "is not paused") || strings.Contains(err.Error(), "is restarting")) {
		return nil
	}
	return err
}

// crash kills a container and starts it again: what it had written is there, what it had not is gone.
func (s *stack) crash(name string) fault {
	return fault{name: name + " killed", least: 500 * time.Millisecond, most: 10 * time.Second,
		break_: func(ctx context.Context) error { return do(ctx, "kill", s.container(name)) },
		mend:   func(ctx context.Context) error { return do(ctx, "start", s.container(name)) }}
}

func (s *stack) nats(ctx context.Context) error {
	// All but what the cluster needs is the configuration of the other tests.
	conf := filepath.Join(s.dir, "nats.conf")
	if err := os.WriteFile(conf, []byte("max_payload: 2MB\n"), 0o644); err != nil { //nolint:gosec // G306: read in containers
		return err
	}
	for n := range 3 {
		name := fmt.Sprintf("nats%d", n+1)
		if err := s.run(ctx, name, "-v", conf+":/lab/nats.conf:ro", s.images["nats"], "-js", "-sd", "/data", "-m", "8222", "--name", name, "--cluster_name", "lab",
			"--cluster", "nats://0.0.0.0:6222", "--routes", "nats://nats1:6222,nats://nats2:6222,nats://nats3:6222", "-c", "/lab/nats.conf"); err != nil {
			return err
		}
	}
	return nil
}

func shapes() map[string]shape {
	natsEnv := []string{"RELAY_LOG=nats", "RELAY_WAKE=nats", "RELAY_NATS_REPLICAS=3", "RELAY_NATS_URL=nats://nats1:4222,nats://nats2:4222,nats://nats3:4222"}
	return map[string]shape{
		"sqlite":   {processes: 1},
		"postgres": {processes: 4},
		"nats": {processes: 4, broker: true, env: natsEnv, before: func(ctx context.Context, s *stack) error { return s.nats(ctx) },
			faults: func(s *stack) []fault { return []fault{s.crash("nats1"), s.crash("nats2"), s.crash("nats3")} }},
		"valkey": {processes: 4, proxies: "16379=valkey:6379", env: []string{"RELAY_LOG_CACHE=valkey", "RELAY_WAKE=valkey", "RELAY_LIMITS=valkey", "RELAY_VALKEY_URL=redis://sink:16379"},
			before: func(ctx context.Context, s *stack) error { return s.run(ctx, "valkey", s.images["valkey"]) },
			faults: func(s *stack) []fault { return []fault{s.cut("16379", "Valkey"), s.crash("valkey")} }},
		"pubsub": {processes: 4, broker: true, loose: true, proxies: "18085=pubsub:8085", env: []string{"RELAY_INLET=pubsub", "RELAY_WAKE=pubsub", "RELAY_PUBSUB_PROJECT=relay-test", "RELAY_PUBSUB_REGION=local",
			"PUBSUB_EMULATOR_HOST=sink:18085"},
			before: func(ctx context.Context, s *stack) error {
				return s.run(ctx, "pubsub", s.images["pubsub"], "gcloud", "beta", "emulators", "pubsub", "start", "--host-port=0.0.0.0:8085", "--project=relay-test")
			},
			faults: func(s *stack) []fault { return []fault{s.cut("18085", "Pub/Sub")} }},
		"aws": {processes: 4, broker: true, proxies: "15000=moto:5000", env: []string{"RELAY_INLET=aws", "RELAY_WAKE=aws", "AWS_ENDPOINT_URL=http://sink:15000", "AWS_REGION=us-east-1",
			"AWS_ACCESS_KEY_ID=lab", "AWS_SECRET_ACCESS_KEY=lab"},
			before: func(ctx context.Context, s *stack) error {
				return s.run(ctx, "moto", "--entrypoint", "python", s.images["moto"], "-c", moto)
			},
			faults: func(s *stack) []fault { return []fault{s.cut("15000", "SQS and SNS")} }},
	}
}

// moto starts the stand-in for AWS with its queues in order, which it does not keep by itself.
//
//go:embed moto.py
var moto string

// audit keeps who took each lease and who wrote each position, in the order that the database took them.
const audit = `
CREATE TABLE lab_audit (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, at timestamptz NOT NULL DEFAULT clock_timestamp(), app text NOT NULL, what text NOT NULL,
  grp integer NOT NULL, first integer NOT NULL, last integer NOT NULL, was bigint NOT NULL, value bigint NOT NULL);
CREATE FUNCTION lab_lease() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
  IF TG_OP = 'INSERT' OR NEW.generation <> OLD.generation THEN
    INSERT INTO lab_audit (app, what, grp, first, last, was, value) VALUES (current_setting('application_name'), 'lease', NEW.grp, NEW.rng * NEW.width, (NEW.rng + 1) * NEW.width - 1, 0, NEW.generation);
  END IF; RETURN NULL; END $$;
CREATE FUNCTION lab_position() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
  INSERT INTO lab_audit (app, what, grp, first, last, was, value) VALUES (current_setting('application_name'), 'position', NEW.grp, NEW.partition, NEW.partition,
    CASE WHEN TG_OP = 'UPDATE' THEN OLD.position ELSE 0 END, NEW.position); RETURN NULL; END $$;
CREATE TRIGGER lab_lease AFTER INSERT OR UPDATE ON delivery_leases FOR EACH ROW EXECUTE FUNCTION lab_lease();
CREATE TRIGGER lab_position AFTER INSERT OR UPDATE ON delivery_positions FOR EACH ROW EXECUTE FUNCTION lab_position();`

func chaos(ctx context.Context, args []string) (err error) {
	fs := flag.NewFlagSet("chaos", flag.ContinueOnError)
	name := fs.String("shape", "postgres", "how the relay is set up: sqlite, postgres, nats, valkey, pubsub or aws")
	last := fs.Duration("for", 3*time.Minute, "how long things are broken")
	seed := fs.Uint64("seed", uint64(time.Now().UnixNano()), "the seed of what is broken and when") //nolint:gosec // G115: any will do
	rate := fs.Float64("rate", 20, "records a second")
	long := fs.Bool("long", false, "also pause processes for longer than a lease holds")
	settle := fs.Duration("settle", 30*time.Minute, "how long the relay may go without getting on with what is left")
	if err := fs.Parse(args); err != nil {
		return err
	}
	sh, ok := shapes()[*name]
	if !ok {
		return fmt.Errorf("no shape %q", *name)
	}
	proxies := "15432=postgres:5432"
	if sh.proxies != "" {
		proxies += "," + sh.proxies
	}
	say := func(format string, a ...any) {
		fmt.Printf("%s %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(format, a...))
	}
	say("shape %s, seed %d, for %s", *name, *seed, *last)
	s, err := newStack(ctx, true, proxies)
	if s != nil {
		defer func() { s.close(); say("the logs are in %s", s.dir) }()
	}
	if err != nil {
		return err
	}
	lite := *name == "sqlite"
	if err := s.setUp(ctx, sh, lite); err != nil {
		return err
	}
	say("%d processes run", len(s.relays))

	targets := make([]string, 0, len(s.relays))
	for _, r := range s.relays {
		targets = append(targets, r.name+":8080")
	}
	var all, well []string
	for n := range receivers {
		all = append(all, sink.Receiver(n+1))
		if n < wellReceivers {
			well = append(well, sink.Receiver(n+1))
		}
	}
	send := func(d time.Duration) error {
		return s.call(ctx, http.MethodPost, "/send", sink.Load{Relay: relayHost, Targets: targets, Servers: senders, Authors: 24, Rate: *rate, Seconds: int(d.Seconds()), Edits: 5, Deletes: 7, Size: 500}, nil)
	}
	const calm, ill = 20 * time.Second, 60 * time.Second
	// Posts never stop for good in a relay that is in use: without another author's, it cannot tell a record that
	// fails from a participant that does (ADR-0004 §5).
	trickle := func() error {
		return s.call(ctx, http.MethodPost, "/send", sink.Load{Relay: relayHost, Targets: targets, Servers: senders, Authors: 24, Records: 2, Size: 500}, nil)
	}
	if err := send(calm + ill + *last); err != nil {
		return err
	}
	var problems []string

	// Others stopping must not slow the rest down (NFR-REL-3): compare while nothing else is broken.
	if err := sleep(ctx, calm); err != nil {
		return err
	}
	before, _, err := s.slowest(ctx, well)
	if err != nil {
		return err
	}
	bad := map[string]sink.Behavior{}
	for n, b := range badReceivers {
		bad[sink.Receiver(n)] = b
	}
	if err := s.behave(ctx, bad); err != nil {
		return err
	}
	if err := sleep(ctx, ill/2); err != nil { // the groups put them out
		return err
	}
	if err := s.call(ctx, http.MethodPost, "/latency/reset", nil, nil); err != nil {
		return err
	}
	if err := sleep(ctx, ill/2); err != nil {
		return err
	}
	after, each, err := s.slowest(ctx, well)
	if err != nil {
		return err
	}
	say("the well receivers' worst p99 was %.0f ms while all were well, and %.0f ms beside %d that are not; p99 of each: %s", before, after, len(bad), each)
	if after > max(3*before, 2000) {
		problems = append(problems, fmt.Sprintf("receivers that are not well slow the others down: p99 %.0f ms, then %.0f ms", before, after))
	}

	rng := rand.New(rand.NewPCG(*seed, 0)) //nolint:gosec // G404: to be repeated
	if err := s.breakThings(ctx, rng, *last, s.faults(sh, lite, *long), say); err != nil {
		return err
	}

	say("everything is mended; waiting for what is left")
	mended := map[string]sink.Behavior{}
	for host, b := range bad {
		if b.Every == 0 {
			mended[host] = sink.Behavior{}
		}
	}
	if err := s.behave(ctx, mended); err != nil {
		return err
	}
	start := time.Now()
	report, given, lost, err := s.settle(ctx, all, lite, *settle, trickle)
	if err != nil {
		return err
	}
	loose := map[sink.Swap]bool{}
	say("%d records were taken in %d tries; settled in %s", report.Sent, report.Tries, time.Since(start).Round(time.Second))
	for _, host := range all {
		r := report.Receivers[host]
		say("%-14s %6d came, %4d twice, %4d missing, given up: %v", host, r.Taken, r.Twice, r.Missing, given[host])
		for _, w := range r.Wrong {
			if sh.loose {
				if so, err := s.logged(ctx, w); err != nil {
					return err
				} else if so {
					loose[w] = true
					continue
				}
			}
			problems = append(problems, host+": "+w.String())
		}
	}
	for w := range loose {
		say("the inlet gave them to the log in this order: %s", w)
	}
	problems = append(problems, lost...)
	if !lite {
		ps, n, err := s.fence(ctx)
		if err != nil {
			return err
		}
		say("%d positions were written, each by the holder of the lease but for %d", n, len(ps))
		problems = append(problems, ps...)
	}
	if len(problems) > 0 {
		return fmt.Errorf("the relay broke its promises (shape %s, seed %d):\n%s", *name, *seed, strings.Join(problems, "\n"))
	}
	say("the relay kept its promises")
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// setUp starts what the relay stands on, gives it its participants, and starts its processes.
func (s *stack) setUp(ctx context.Context, sh shape, lite bool) error {
	env := func(name string) []string {
		if lite {
			return []string{"RELAY_DATABASE=sqlite", "RELAY_DATABASE_URL=/db/relay.db"}
		}
		return append([]string{"RELAY_DATABASE=postgres", "RELAY_DATABASE_URL=" + pgURL + name}, sh.env...)
	}
	if !lite {
		if err := s.postgres(ctx); err != nil {
			return err
		}
	}
	if sh.before != nil {
		if err := sh.before(ctx, s); err != nil {
			return err
		}
	}
	if err := s.once(ctx, env("schema"), "schema", "apply"); err != nil {
		return err
	}
	if sh.broker {
		if err := until(ctx, time.Minute, "the broker", func() error { return s.once(ctx, env("broker"), "broker", "apply") }); err != nil {
			return err
		}
	}
	rows := participants(receivers, senders)
	if lite {
		db, err := sql.Open("sqlite", filepath.Join(s.dir, "db/relay.db"))
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		for _, r := range rows {
			if _, err := db.ExecContext(ctx, "INSERT INTO participants ("+strings.Join(participantColumns, ", ")+", delivering_since) VALUES (?"+strings.Repeat(", ?", len(r)-1)+", strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))", r...); err != nil { //nolint:gosec // G202: our own names
				return err
			}
		}
	} else {
		if _, err := s.db.CopyFrom(ctx, pgx.Identifier{"participants"}, participantColumns, pgx.CopyFromRows(rows)); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, "UPDATE participants SET delivering_since = now()"); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, audit); err != nil {
			return err
		}
	}
	// Clocks that are wrong, one ahead and one behind.
	if err := s.build(ctx, "relay-fast", "./cmd/relay", 10*time.Minute); err != nil {
		return err
	}
	if err := s.build(ctx, "relay-slow", "./cmd/relay", -10*time.Minute); err != nil {
		return err
	}
	skews := []time.Duration{0, 10 * time.Minute, -10 * time.Minute, 0}
	for n := range sh.processes {
		name := fmt.Sprintf("relay%d", n+1)
		if err := s.start(ctx, name, skews[n], append(env(name), "RELAY_SHUTDOWN_TIMEOUT=8s"), nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *stack) faults(sh shape, lite, long bool) []fault {
	var fs []fault
	for _, r := range s.relays {
		c := s.container(r.name)
		fs = append(fs, s.crash(r.name),
			fault{name: r.name + " paused", least: time.Second, most: 20 * time.Second,
				break_: func(ctx context.Context) error { return do(ctx, "pause", c) },
				mend:   func(ctx context.Context) error { return do(ctx, "unpause", c) }},
			fault{name: r.name + " replaced", most: time.Second, // told to stop, as an update does
				break_: func(ctx context.Context) error { _, err := docker(ctx, "stop", "-t", "10", c); return err },
				mend:   func(ctx context.Context) error { return do(ctx, "start", c) }})
		if long {
			fs = append(fs, fault{name: r.name + " paused past its leases", least: 190 * time.Second, most: 220 * time.Second,
				break_: func(ctx context.Context) error { return do(ctx, "pause", c) },
				mend:   func(ctx context.Context) error { return do(ctx, "unpause", c) }})
		}
	}
	if !lite {
		fs = append(fs, s.cut("15432", "PostgreSQL"), s.crash("postgres"))
	}
	if sh.faults != nil {
		fs = append(fs, sh.faults(s)...)
	}
	return fs
}

// breakThings breaks one thing or two at a time, and mends each after a while, until the time is over.
func (s *stack) breakThings(ctx context.Context, rng *rand.Rand, d time.Duration, faults []fault, say func(string, ...any)) error {
	type broken struct {
		fault
		until time.Time
	}
	var now []broken
	busy := func(f fault) bool { // a container has one thing wrong with it at a time
		word, _, _ := strings.Cut(f.name, " ")
		return slices.ContainsFunc(now, func(b broken) bool { w, _, _ := strings.Cut(b.name, " "); return w == word })
	}
	mend := func(all bool) error {
		for i := 0; i < len(now); {
			if !all && time.Now().Before(now[i].until) {
				i++
				continue
			}
			if err := now[i].mend(ctx); err != nil {
				return err
			}
			say("  mended: %s", now[i].name)
			now = slices.Delete(now, i, i+1)
		}
		return nil
	}
	end := time.Now().Add(d)
	next := time.Now()
	for time.Now().Before(end) {
		if err := mend(false); err != nil {
			return err
		}
		if time.Now().After(next) && len(now) < 2 {
			f := faults[rng.IntN(len(faults))]
			// Two of three brokers down is not one failure (NFR-REL-1).
			if !busy(f) && (!strings.HasPrefix(f.name, "nats") || !slices.ContainsFunc(now, func(b broken) bool { return strings.HasPrefix(b.name, "nats") })) {
				hold := f.least + time.Duration(rng.Int64N(int64(f.most-f.least)+1))
				say("broken: %s, for %s", f.name, hold.Round(100*time.Millisecond))
				if err := f.break_(ctx); err != nil {
					return err
				}
				now = append(now, broken{f, time.Now().Add(hold)})
			}
			next = time.Now().Add(time.Duration(1+rng.IntN(8)) * time.Second)
		}
		if err := sleep(ctx, 200*time.Millisecond); err != nil {
			return err
		}
	}
	return mend(true)
}

func (s *stack) report(ctx context.Context, hosts []string) (r sink.Report, err error) {
	return r, s.call(ctx, http.MethodGet, "/report?"+url.Values{"receiver": hosts}.Encode(), nil, &r)
}

func (s *stack) slowest(ctx context.Context, hosts []string) (worst float64, each string, err error) {
	r, err := s.report(ctx, hosts)
	for _, h := range hosts {
		v := r.Receivers[h].Latency
		worst = max(worst, v[2])
		each += fmt.Sprintf(" %s %.0f/%.0f", strings.TrimSuffix(h, "."+sink.Domain), v[0], v[2])
	}
	return worst, each, err
}

// settle waits until every record that was taken came to every receiver, or is counted as given up with a reason. How
// long that takes does not matter: it ends without only when nothing got on for as long as stall, which is more than the
// longest wait between two tries of a record that is given up after delivery.AwayAfter.
func (s *stack) settle(ctx context.Context, hosts []string, lite bool, stall time.Duration, trickle func() error) (r sink.Report, given map[string]map[string]int64, lost []string, err error) {
	end := time.Now().Add(stall)
	least := map[string]int64{} // the fewest left of each receiver
	var last time.Time
	for {
		if r, err = s.report(ctx, hosts); err != nil {
			return r, nil, nil, err
		}
		if given, err = s.givenUp(ctx, lite); err != nil {
			// The database may be on its way back.
			if time.Now().After(end) {
				return r, nil, nil, err
			}
			if err := sleep(ctx, time.Second); err != nil {
				return r, nil, nil, err
			}
			continue
		}
		lost = nil
		for _, h := range hosts {
			var n int64
			for _, v := range given[h] {
				n += v
			}
			left := max(r.Receivers[h].Missing-n, 0)
			if was, ok := least[h]; !ok || left < was {
				least[h] = left
				end = time.Now().Add(stall)
			}
			if m := r.Receivers[h].Missing; left > 0 {
				lost = append(lost, fmt.Sprintf("%s: %d records of %d did not come, and only %d were given up", h, m, r.Sent, n))
			}
		}
		if !r.Sending && len(lost) == 0 || time.Now().After(end) {
			if r.Sending {
				lost = append(lost, "the relay does not take records")
			}
			return r, given, lost, nil
		}
		if !r.Sending && time.Since(last) > 10*time.Second {
			last = time.Now()
			if err := trickle(); err != nil {
				return r, nil, nil, err
			}
		}
		if err := sleep(ctx, time.Second); err != nil {
			return r, nil, nil, err
		}
	}
}

// logged tells whether the log has two records in the order in which they came.
func (s *stack) logged(ctx context.Context, w sink.Swap) (so bool, err error) {
	const of = "(SELECT min(position) FROM log_records WHERE activity = $%d)"
	err = s.db.QueryRow(ctx, "SELECT coalesce("+fmt.Sprintf(of, 1)+" > "+fmt.Sprintf(of, 2)+", false)",
		sink.Activity(w.Author, int(w.Late)), sink.Activity(w.Author, int(w.Early))).Scan(&so)
	return so, err
}

func (s *stack) givenUp(ctx context.Context, lite bool) (map[string]map[string]int64, error) {
	out := map[string]map[string]int64{}
	add := func(host, reason string, n int64) {
		if out[host] == nil {
			out[host] = map[string]int64{}
		}
		out[host][reason] = n
	}
	const query = "SELECT host, reason, total FROM delivery_given_up"
	if lite {
		db, err := sql.Open("sqlite", filepath.Join(s.dir, "db/relay.db")+"?_pragma=busy_timeout(10000)")
		if err != nil {
			return nil, err
		}
		defer func() { _ = db.Close() }()
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var host, reason string
			var n int64
			if err := rows.Scan(&host, &reason, &n); err != nil {
				return nil, err
			}
			add(host, reason, n)
		}
		return out, rows.Err()
	}
	rows, err := s.db.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	var host, reason string
	var n int64
	_, err = pgx.ForEachRow(rows, []any{&host, &reason, &n}, func() error { add(host, reason, n); return nil })
	return out, err
}

// fence checks that each position was written by the process that held the lease then, and never went back.
func (s *stack) fence(ctx context.Context) (problems []string, writes int, err error) {
	rows, err := s.db.Query(ctx, "SELECT app, what, grp, first, last, was, value FROM lab_audit ORDER BY id")
	if err != nil {
		return nil, 0, err
	}
	holder := map[[2]int]string{} // by group and partition
	var app, what string
	var grp, first, last int
	var was, value int64
	_, err = pgx.ForEachRow(rows, []any{&app, &what, &grp, &first, &last, &was, &value}, func() error {
		if what == "lease" {
			for p := first; p <= min(last, kernel.Partitions-1); p++ {
				holder[[2]int{grp, p}] = app
			}
			return nil
		}
		writes++
		if h := holder[[2]int{grp, first}]; h != app {
			problems = append(problems, fmt.Sprintf("group %d, partition %d: %s wrote the position while %s held the lease", grp, first, app, h))
		}
		if value < was {
			problems = append(problems, fmt.Sprintf("group %d, partition %d: %s took the position back from %d to %d", grp, first, app, was, value))
		}
		return nil
	})
	if writes == 0 && err == nil {
		err = errors.New("the audit saw no position")
	}
	return problems, writes, err
}
