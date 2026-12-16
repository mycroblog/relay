// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mycroblog/relay/test/lab/sink"
)

const relayHost = "relay.lab.example"

// stack is the containers of one run, on a network of their own.
type stack struct {
	name   string // of the network, and the beginning of the containers' names
	dir    string
	images map[string]string
	base   string // the image that the binaries run in
	ctl    string // the sink's control
	db     *pgxpool.Pool
	relays []*relay
	owned  []string // containers
	dns    string   // the sink's address
}

// relay is a process of the relay.
type relay struct {
	name string
	args []string // of docker run, to make it again
	skew time.Duration
}

func docker(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // G204: our own arguments
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errs.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

var imageLine = regexp.MustCompile(`(?m)^  (\w+):\n(?:    .*\n)*?    image: (\S+)`)

// newStack makes the network, the sink and the key, and builds the binaries.
func newStack(ctx context.Context, keep bool, proxies string) (*stack, error) {
	compose, err := os.ReadFile("dev/compose.yaml")
	if err != nil {
		return nil, fmt.Errorf("run it in the root of the repository: %w", err)
	}
	s := &stack{name: "relay-lab-" + strings.ToLower(rand.Text()[:6]), images: map[string]string{}}
	for _, m := range imageLine.FindAllStringSubmatch(string(compose), -1) {
		s.images[m[1]] = m[2]
	}
	s.base = s.images["postgres"]
	if s.base == "" || s.images["nats"] == "" || s.images["valkey"] == "" {
		return nil, errors.New("dev/compose.yaml does not name the images")
	}
	if s.dir, err = filepath.Abs(filepath.Join("test/lab/.state", s.name)); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, "db"), 0o755); err != nil { //nolint:gosec // G301: read in containers
		return nil, err
	}
	if err := s.build(ctx, "lab", "./test/lab", 0); err != nil {
		return nil, err
	}
	if err := s.build(ctx, "relay", "./cmd/relay", 0); err != nil {
		return nil, err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(s.dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return nil, err
	}
	if _, err := docker(ctx, "network", "create", s.name); err != nil {
		return nil, err
	}
	if err := s.run(ctx, "sink", "-p", "127.0.0.1::8080", "--ulimit", "nofile=1048576:1048576", "--user", "0:0", "-v", s.dir+":/lab",
		"-e", "LAB_KEEP="+strconv.FormatBool(keep), "-e", "LAB_PROXIES="+proxies, "--entrypoint", "/lab/lab", s.base, "sink"); err != nil {
		return s, err
	}
	port, err := s.port(ctx, "sink", "8080")
	if err != nil {
		return s, err
	}
	s.ctl = "http://" + port
	if s.dns, err = docker(ctx, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", s.container("sink")); err != nil {
		return s, err
	}
	if err := os.WriteFile(filepath.Join(s.dir, "resolv.conf"), []byte("nameserver "+s.dns+"\noptions ndots:0\n"), 0o644); err != nil { //nolint:gosec // G306: read in containers
		return s, err
	}
	return s, until(ctx, time.Minute, "the sink", func() error { return s.call(ctx, http.MethodGet, "/ready", nil, nil) })
}

// build builds a binary for the containers; one with a skew takes the time for later or earlier by it. Only Go's
// own time.Now is replaced, so that the relay has nothing in it for the tests.
func (s *stack) build(ctx context.Context, name, pkg string, skew time.Duration) error {
	args := []string{"build", "-o", filepath.Join(s.dir, name)}
	if skew != 0 {
		goroot, err := exec.CommandContext(ctx, "go", "env", "GOROOT").Output()
		if err != nil {
			return err
		}
		path := filepath.Join(strings.TrimSpace(string(goroot)), "src/time/time.go")
		src, err := os.ReadFile(path) //nolint:gosec // G304: of the Go installation
		if err != nil {
			return err
		}
		const now = "\tsec, nsec, mono := runtimeNow()\n\tif mono == 0 {"
		if bytes.Count(src, []byte(now)) != 1 {
			return errors.New("time.Now is not as it was: the skew has to be put in another way")
		}
		changed := bytes.Replace(src, []byte(now), fmt.Appendf(nil, "\tsec, nsec, mono := runtimeNow()\n\tsec += %d\n\tif mono == 0 {", int64(skew.Seconds())), 1)
		file := filepath.Join(s.dir, name+"-time.go")
		if err := os.WriteFile(file, changed, 0o600); err != nil { //nolint:gosec // G703: our own names
			return err
		}
		overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{path: file}})
		if err != nil {
			return err
		}
		if err := os.WriteFile(file+".json", overlay, 0o600); err != nil {
			return err
		}
		args = append(args, "-overlay", file+".json")
	}
	c := exec.CommandContext(ctx, "go", append(args, pkg)...) //nolint:gosec // G204: our own packages
	c.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("building %s: %w: %s", pkg, err, out)
	}
	return nil
}

func (s *stack) container(name string) string { return s.name + "-" + name }

// run starts a container on the network under a name.
func (s *stack) run(ctx context.Context, name string, args ...string) error {
	s.owned = append(s.owned, s.container(name))
	_, err := docker(ctx, append([]string{"run", "-d", "--name", s.container(name), "--hostname", name, "--network", s.name, "--network-alias", name}, args...)...)
	return err
}

func (s *stack) port(ctx context.Context, name, port string) (string, error) {
	return docker(ctx, "port", s.container(name), port+"/tcp")
}

// close removes the containers of the run, their volumes and the network. The logs stay in the directory.
func (s *stack) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if s.db != nil {
		s.db.Close()
	}
	for _, c := range s.owned {
		if f, err := os.Create(filepath.Join(s.dir, strings.TrimPrefix(c, s.name+"-")+".log")); err == nil { //nolint:gosec // G304: our own names
			l := exec.CommandContext(ctx, "docker", "logs", c) //nolint:gosec // G204: as above
			l.Stdout, l.Stderr = f, f
			_ = l.Run()
			_ = f.Close()
		}
		if _, err := docker(ctx, "rm", "-f", "-v", c); err != nil && !strings.Contains(err.Error(), "No such container") {
			fmt.Fprintln(os.Stderr, "lab:", err)
		}
	}
	if _, err := docker(ctx, "network", "rm", s.name); err != nil {
		fmt.Fprintln(os.Stderr, "lab:", err)
	}
	for _, big := range []string{"lab", "relay", "relay-fast", "relay-slow"} {
		_ = os.Remove(filepath.Join(s.dir, big))
	}
}

func until(ctx context.Context, within time.Duration, what string, f func() error) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for {
		err := f()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: not within %s: %w", what, within, err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// call asks the sink.
func (s *stack) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, s.ctl+path, body)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(res.Body)
		return fmt.Errorf("sink: %s: %d %s", path, res.StatusCode, b)
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

func (s *stack) behave(ctx context.Context, b map[string]sink.Behavior) error {
	return s.call(ctx, http.MethodPost, "/behavior", b, nil)
}

// postgres starts a PostgreSQL that keeps its promises, as one that a relay stands on does.
func (s *stack) postgres(ctx context.Context, args ...string) error {
	// A port of our own choice: one that Docker chooses is another when the container starts again.
	l, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // at once
	if err != nil {
		return err
	}
	port := l.Addr().String()
	_ = l.Close()
	if err := s.run(ctx, "postgres", append([]string{"-e", "POSTGRES_PASSWORD=postgres", "-p", port + ":5432", "--shm-size", "2g", s.images["postgres"],
		"postgres", "-c", "max_connections=1000", "-c", "track_wal_io_timing=on"}, args...)...); err != nil {
		return err
	}
	if s.db, err = pgxpool.New(ctx, "postgres://postgres:postgres@"+port+"/postgres"); err != nil {
		return err
	}
	return until(ctx, time.Minute, "PostgreSQL", func() error {
		_, err := docker(ctx, "exec", s.container("postgres"), "pg_isready", "-U", "postgres", "-h", "127.0.0.1")
		return err
	})
}

// relayArgs are the arguments of docker run for a process of the relay.
func (s *stack) relayArgs(name, binary string, env, limits []string) []string {
	args := []string{"-d", "--name", s.container(name), "--hostname", name, "--network", s.name, "--network-alias", name,
		"--user", strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()), "--ulimit", "nofile=1048576:1048576",
		"-v", s.dir + "/" + binary + ":/relay:ro", "-v", s.dir + ":/lab:ro", "-v", s.dir + "/db:/db", "-v", s.dir + "/resolv.conf:/etc/resolv.conf:ro",
		"-e", "RELAY_HOST=" + relayHost, "-e", "RELAY_KEY_FILE=/lab/key.pem", "-e", "RELAY_LISTEN=:8080", "-e", "SSL_CERT_FILE=/lab/ca.pem",
		"-e", "RELAY_ALLOW_PRIVATE_NETWORKS=true"}
	args = append(args, limits...)
	for _, e := range env {
		args = append(args, "-e", e)
	}
	return append(args, "--entrypoint", "/relay", s.base)
}

// once runs a command of the relay to its end.
func (s *stack) once(ctx context.Context, env []string, command ...string) error {
	args := append([]string{"run", "--rm"}, s.relayArgs("once", "relay", env, nil)[1:]...)
	_, err := docker(ctx, append(args, command...)...)
	return err
}

// start starts a process of the relay, and waits until it takes requests. It is started again when it ends by itself,
// as everywhere that relays run: one that starts while its database is away ends (ADR-0013).
func (s *stack) start(ctx context.Context, name string, skew time.Duration, env, limits []string) error {
	binary := "relay"
	if skew > 0 {
		binary = "relay-fast"
	} else if skew < 0 {
		binary = "relay-slow"
	}
	r := &relay{name: name, skew: skew, args: append(append([]string{"run", "--restart", "on-failure"}, s.relayArgs(name, binary, env, limits)...), "serve")}
	s.relays = append(s.relays, r)
	s.owned = append(s.owned, s.container(name))
	if _, err := docker(ctx, r.args...); err != nil {
		return err
	}
	return s.ready(ctx, name)
}

func (s *stack) ready(ctx context.Context, name string) error {
	return until(ctx, time.Minute, name, func() error {
		_, err := docker(ctx, "exec", s.container(name), "wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/readyz")
		return err
	})
}

// cpu returns the CPU time that a container has used.
func (s *stack) cpu(ctx context.Context, name string) (time.Duration, error) {
	out, err := docker(ctx, "exec", s.container(name), "cat", "/sys/fs/cgroup/cpu.stat")
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "usage_usec "); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			return time.Duration(n) * time.Microsecond, err
		}
	}
	return 0, errors.New("no cpu.stat")
}

// participants are the rows of servers that joined: receivers and senders, with the delivery going to them.
func participants(receivers, senders int) (rows [][]any) {
	add := func(host string) {
		rows = append(rows, []any{host, "https://" + host + "/actor", "https://" + host + "/inbox", "mastodon", "https://" + host + "/follow", []byte("{}"), "accepted", "delivering", true, int64(1), "lab", "1"})
	}
	for n := range senders {
		add(sink.Sender(n + 1))
	}
	for n := range receivers {
		add(sink.Receiver(n + 1))
	}
	return rows
}

var participantColumns = []string{"host", "actor", "inbox", "method", "follow_id", "follow_activity", "approval", "delivery", "accept_delivered", "version", "software_name", "software_version"}
