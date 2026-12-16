// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// verifying times how long a signature takes to check, without the fetch of its key (ADR-0013 §4). The instrument
// follows the provider that is set when the process starts.
var verifying, _ = otel.Meter("github.com/mycroblog/relay/internal/app/signature").Float64Histogram("relay.signature.verify.duration",
	metric.WithDescription("How long a signature took to check, by kind"), metric.WithUnit("s"),
	metric.WithExplicitBucketBoundaries(.0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25))

func verified(ctx context.Context, kind string, start time.Time) {
	verifying.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attribute.String("kind", kind)))
}
