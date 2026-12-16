// SPDX-License-Identifier: AGPL-3.0-only

package outbound

import (
	"context"
	"net/http"
	"runtime"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// signing times how long a signature takes to make (ADR-0013 §4). The instrument follows the provider that is set
// when the process starts; the name and the unit are right, so that it has no error.
var signing, _ = otel.Meter("github.com/mycroblog/relay/internal/app/outbound").Float64Histogram("relay.signature.sign.duration",
	metric.WithDescription("How long the signature of a request took to make"), metric.WithUnit("s"),
	metric.WithExplicitBucketBoundaries(.0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25))

// signers are the signatures being made at once: as many as the CPUs that the process may use. More would only take
// turns, and hold up the answers that come meanwhile.
var signers = make(chan struct{}, runtime.GOMAXPROCS(0))

type ownKey struct{}

// WithOwn returns a context in which own is told, with true and then with false, around what a request waits for in
// this process and not for the other server.
func WithOwn(ctx context.Context, own func(bool)) context.Context {
	return context.WithValue(ctx, ownKey{}, own)
}

// sign makes the signature of a request once its turn has come. It is most of what a delivery costs this process.
func sign(ctx context.Context, o signature.Outgoing, key signature.Signer, scheme signature.Scheme) (http.Header, error) {
	if own, ok := ctx.Value(ownKey{}).(func(bool)); ok {
		own(true)
		defer own(false)
	}
	select {
	case signers <- struct{}{}:
		defer func() { <-signers }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	start := time.Now()
	h, err := signature.Sign(o, key, scheme)
	signing.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attribute.String("scheme", string(scheme))))
	return h, err
}
