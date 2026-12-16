// SPDX-License-Identifier: AGPL-3.0-only

// Package brokertest gives tests the brokers of dev/compose.yaml, each from its own variable, which `task test`
// sets. Without it the test fails, unless RELAY_TEST_SKIP_BROKERS=1 says to skip it, as dbtest does.
package brokertest

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/valkey-io/valkey-go"
)

// Name returns a new name for the resources of one test.
func Name() string { return "t" + strings.ToLower(rand.Text()) }

func variable(t testing.TB, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		if os.Getenv("RELAY_TEST_SKIP_BROKERS") == "1" {
			t.Skip("RELAY_TEST_SKIP_BROKERS=1")
		}
		t.Fatal(name + " is not set; run the tests with `task test`, or set RELAY_TEST_SKIP_BROKERS=1")
	}
	return v
}

// NATS connects to the server of RELAY_TEST_NATS_URL.
func NATS(t testing.TB) *nats.Conn {
	t.Helper()
	c, err := nats.Connect(variable(t, "RELAY_TEST_NATS_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// Valkey connects to the server of RELAY_TEST_VALKEY_URL.
func Valkey(t testing.TB) valkey.Client {
	t.Helper()
	o, err := valkey.ParseURL(variable(t, "RELAY_TEST_VALKEY_URL"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := valkey.NewClient(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

// RemoveStreams removes the streams whose names start with the prefix.
func RemoveStreams(t testing.TB, prefix string) {
	t.Helper()
	c, err := nats.Connect(variable(t, "RELAY_TEST_NATS_URL"))
	if err != nil {
		t.Error(err)
		return
	}
	defer c.Close()
	js, err := jetstream.New(c)
	if err != nil {
		t.Error(err)
		return
	}
	names := js.StreamNames(context.Background(), jetstream.WithStreamListSubject(prefix+".>"))
	for n := range names.Name() {
		if err := js.DeleteStream(context.Background(), n); err != nil {
			t.Error(err)
		}
	}
}

// The settings of `task cloud`: with them, the tests of the clouds run against the caller's own account in place of
// the emulators (ADR-0010 §3; test/cloud/README.md). Nothing else sets them.
const (
	realProject = "RELAY_CLOUD_PUBSUB_PROJECT"
	realRegion  = "RELAY_CLOUD_PUBSUB_REGION"
	realAWS     = "RELAY_CLOUD_AWS"
)

// PubSub returns the project and the region that the clients of Pub/Sub that the test makes use: the emulator of
// RELAY_TEST_PUBSUB_HOST, or Pub/Sub itself when real.
func PubSub(t testing.TB) (project, region string, real bool) {
	t.Helper()
	if p := os.Getenv(realProject); p != "" {
		return p, variable(t, realRegion), true
	}
	if os.Getenv(realAWS) != "" {
		t.Skip(realProject + " is not set")
	}
	t.Setenv("PUBSUB_EMULATOR_HOST", variable(t, "RELAY_TEST_PUBSUB_HOST"))
	return "relay-test", "", false
}

// AWS points the clients of AWS that the test makes at the server of RELAY_TEST_AWS_ENDPOINT, or leaves them to the
// credentials of the environment when real.
func AWS(t testing.TB) (real bool) {
	t.Helper()
	if os.Getenv(realAWS) != "" {
		return true
	}
	if os.Getenv(realProject) != "" {
		t.Skip(realAWS + " is not set")
	}
	t.Setenv("AWS_ENDPOINT_URL", variable(t, "RELAY_TEST_AWS_ENDPOINT"))
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	return false
}
