// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/test/lab/sink"
)

// Measured is what a load came to (ADR-0010 §5).
type Measured struct {
	Receivers int     `json:"receivers"`
	Processes int     `json:"processes"`
	CPUs      float64 `json:"cpus"` // of each process
	Unwell    float64 `json:"unwell"`
	Delay     int     `json:"delay"` // of a well receiver's answer, in milliseconds

	// As fast as the relay takes and delivers.
	Records        int64   `json:"records"`
	IntakeRate     float64 `json:"intake_rate"`     // records taken a second
	Deliveries     int64   `json:"deliveries"`      // that came to well receivers
	DeliveryRate   float64 `json:"delivery_rate"`   // a second, from the first record until the last came
	RelayCPU       float64 `json:"relay_cpu"`       // of the processes together, in cores
	DatabaseCPU    float64 `json:"database_cpu"`    // in cores
	SinkCPU        float64 `json:"sink_cpu"`        // in cores: whether the lab itself is what is slow
	CommitsRecord  float64 `json:"commits_record"`  // of the database, a record
	WALRecord      float64 `json:"wal_record"`      // bytes, a record
	TuplesRecord   float64 `json:"tuples_record"`   // written, a record
	CPUPerDelivery float64 `json:"cpu_per_deliver"` // of the relay, in microseconds

	// At a steady part of that.
	SteadyRate float64   `json:"steady_rate"` // records a second
	Latency    []float64 `json:"latency"`     // p50, p90, p99, p99.9 and the last, in milliseconds
	// Behind is how many deliveries had not come when the steady load ended.
	Behind int64 `json:"behind"`
}

type usageAt struct {
	at                  time.Time
	relay, db, sink     time.Duration
	commits, wal, tuple int64
}

func (s *stack) usage(ctx context.Context) (u usageAt, err error) {
	u.at = time.Now()
	for _, r := range s.relays {
		d, err := s.cpu(ctx, r.name)
		if err != nil {
			return u, err
		}
		u.relay += d
	}
	if u.db, err = s.cpu(ctx, "postgres"); err != nil {
		return u, err
	}
	if u.sink, err = s.cpu(ctx, "sink"); err != nil {
		return u, err
	}
	return u, s.db.QueryRow(ctx, `SELECT xact_commit, (pg_current_wal_lsn() - '0/0')::bigint, tup_inserted + tup_updated + tup_deleted
		FROM pg_stat_database WHERE datname = current_database()`).Scan(&u.commits, &u.wal, &u.tuple)
}

func load(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	receivers := fs.String("receivers", "1,100,1000,25000", "the numbers of receivers to measure with")
	processes := fs.String("processes", "1,2,4", "the numbers of processes to measure with")
	cpus := fs.Float64("cpus", 2, "the CPUs of each process")
	dbCPUs := fs.Float64("db-cpus", 4, "the CPUs of the database")
	total := fs.Int("deliveries", 200000, "about how many deliveries to measure the capacity with")
	records := fs.Int("records", 20000, "the most records to measure the capacity with")
	unwell := fs.Float64("unwell", 0, "the share of the receivers that are slow or answer nothing, half of each")
	delay := fs.Int("delay", 0, "how long a well receiver takes to answer, in milliseconds")
	share := fs.Float64("share", 0.5, "the part of the capacity that the steady load is")
	steady := fs.Duration("steady", 30*time.Second, "how long the steady load lasts")
	env := fs.String("env", "", "more settings of the relay: NAME=value, separated by commas")
	out := fs.String("out", "", "a file to add the results to, a line of JSON for each")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var more []string
	if *env != "" {
		more = strings.Split(*env, ",")
	}
	fmt.Printf("%d CPUs here; each process has %g and the database %g\n", runtime.NumCPU(), *cpus, *dbCPUs)
	for r := range strings.SplitSeq(*receivers, ",") {
		for p := range strings.SplitSeq(*processes, ",") {
			m := Measured{CPUs: *cpus, Unwell: *unwell, Delay: *delay}
			var err error
			if m.Receivers, err = strconv.Atoi(r); err != nil {
				return err
			}
			if m.Processes, err = strconv.Atoi(p); err != nil {
				return err
			}
			if err := measure(ctx, &m, *dbCPUs, *total, *records, *share, *steady, more); err != nil {
				return fmt.Errorf("%s receivers, %s processes: %w", r, p, err)
			}
			line, err := json.Marshal(m)
			if err != nil {
				return err
			}
			fmt.Println(string(line))
			if *out != "" {
				f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644) //nolint:gosec // G302, G304: the caller's file, to be read
				if err != nil {
					return err
				}
				_, err = f.Write(append(line, '\n'))
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func measure(ctx context.Context, m *Measured, dbCPUs float64, total, most int, share float64, steady time.Duration, more []string) error {
	s, err := newStack(ctx, false, "")
	if s != nil {
		defer s.close()
	}
	if err != nil {
		return err
	}
	if err := s.postgres(ctx, "-c", "shared_buffers=1GB"); err != nil {
		return err
	}
	if _, err := docker(ctx, "update", "--cpus", strconv.FormatFloat(dbCPUs, 'f', -1, 64), s.container("postgres")); err != nil {
		return err
	}
	env := append([]string{"RELAY_DATABASE=postgres", "RELAY_DATABASE_URL=postgres://postgres:postgres@postgres:5432/postgres"}, more...)
	if err := s.once(ctx, env, "schema", "apply"); err != nil {
		return err
	}
	// One sender that takes none of its own records: what comes is records times receivers.
	if _, err := s.db.CopyFrom(ctx, pgx.Identifier{"participants"}, participantColumns, pgx.CopyFromRows(participants(m.Receivers, 1))); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, "UPDATE participants SET delivering_since = now()"); err != nil {
		return err
	}
	// A participant is written down once in every partition as it joins, which is not a cost of the records.
	if _, err := s.db.Exec(ctx, `INSERT INTO delivery_joined (host, partition, since)
		SELECT host, n, delivering_since FROM participants, generate_series(0, $1 - 1) AS n`, kernel.Partitions); err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, "VACUUM ANALYZE"); err != nil {
		return err
	}
	bad := map[string]sink.Behavior{}
	if m.Delay > 0 {
		for n := range m.Receivers {
			bad[sink.Receiver(n+1)] = sink.Behavior{Delay: m.Delay, Far: true}
		}
	}
	unwell := int(m.Unwell * float64(m.Receivers))
	for n := range unwell {
		b := sink.Behavior{Hang: true, Status: 0}
		if n%2 == 1 {
			b = sink.Behavior{Delay: 8000}
		}
		bad[sink.Receiver(n+1)] = b
	}
	if err := s.behave(ctx, bad); err != nil {
		return err
	}
	var targets []string
	for n := range m.Processes {
		name := fmt.Sprintf("relay%d", n+1)
		if err := s.start(ctx, name, 0, env, []string{"--cpus", strconv.FormatFloat(m.CPUs, 'f', -1, 64)}); err != nil {
			return err
		}
		targets = append(targets, name+":8080")
	}
	well := int64(m.Receivers - unwell)
	const authors = 256
	send := func(records int, rate float64) error {
		return s.call(ctx, http.MethodPost, "/send", sink.Load{Relay: relayHost, Targets: targets, Servers: 1, Authors: authors, Records: records, Rate: rate, Size: 500}, nil)
	}
	// wait waits until every record came to every well receiver, or nothing more comes, and tells when the last
	// record was taken and the last one came.
	wait := func(base, records int64, within time.Duration) (taken, came time.Time, r sink.Report, err error) {
		end := time.Now().Add(within)
		for {
			if r, err = s.report(ctx, nil); err != nil {
				return taken, came, r, err
			}
			if !r.Sending && taken.IsZero() {
				taken = time.Now()
			}
			if r.Well-base >= records*well {
				return taken, time.Now(), r, nil
			}
			if time.Now().After(end) {
				return taken, came, r, fmt.Errorf("%d of %d deliveries came within %s", r.Well-base, records*well, within)
			}
			if err := sleep(ctx, 100*time.Millisecond); err != nil {
				return taken, came, r, err
			}
		}
	}

	// Once around, so that connections, keys and groups are as they are in use.
	warm := min(authors, max(total/10/max(m.Receivers, 1), 2))
	if err := send(warm, 0); err != nil {
		return err
	}
	if _, _, _, err := wait(0, int64(warm), 15*time.Minute); err != nil {
		return err
	}
	before, err := s.usage(ctx)
	if err != nil {
		return err
	}
	base, err := s.report(ctx, nil)
	if err != nil {
		return err
	}
	m.Records = int64(min(most, max(total/m.Receivers, 4)))
	start := time.Now()
	if err := send(int(m.Records), 0); err != nil {
		return err
	}
	taken, came, r, err := wait(base.Well, m.Records, 15*time.Minute)
	if err != nil {
		return err
	}
	after, err := s.usage(ctx)
	if err != nil {
		return err
	}
	span, n := after.at.Sub(before.at).Seconds(), float64(m.Records)
	m.Deliveries = r.Well - base.Well
	m.IntakeRate, m.DeliveryRate = n/taken.Sub(start).Seconds(), float64(m.Deliveries)/came.Sub(start).Seconds()
	m.RelayCPU, m.DatabaseCPU, m.SinkCPU = (after.relay-before.relay).Seconds()/span, (after.db-before.db).Seconds()/span, (after.sink-before.sink).Seconds()/span
	m.CommitsRecord, m.WALRecord, m.TuplesRecord = float64(after.commits-before.commits)/n, float64(after.wal-before.wal)/n, float64(after.tuple-before.tuple)/n
	m.CPUPerDelivery = float64((after.relay - before.relay).Microseconds()) / float64(m.Deliveries)

	if err := s.call(ctx, http.MethodPost, "/latency/reset", nil, nil); err != nil {
		return err
	}
	m.SteadyRate = share * min(m.IntakeRate, m.DeliveryRate/float64(well))
	count := max(int(m.SteadyRate*steady.Seconds()), 2)
	if base, err = s.report(ctx, nil); err != nil {
		return err
	}
	if err := send(count, m.SteadyRate); err != nil {
		return err
	}
	if err := until(ctx, 2*steady+time.Minute, "the steady load", func() error {
		if r, err = s.report(ctx, nil); err != nil || !r.Sending {
			return err
		}
		return errors.New("still sending")
	}); err != nil {
		return err
	}
	m.Behind = int64(count)*well - (r.Well - base.Well)
	if _, _, r, err = wait(base.Well, int64(count), 15*time.Minute); err != nil {
		return err
	}
	m.Latency = r.Latency
	return nil
}
