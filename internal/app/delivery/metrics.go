// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/mycroblog/relay/internal/domain/delivery"
)

// Metrics count what the delivery does. A nil *Metrics counts nothing.
type Metrics struct {
	sends  metric.Int64Counter
	gaveUp metric.Int64Counter
	lag    metric.Int64Gauge
	out    metric.Int64Gauge
}

// NewMetrics makes the instruments from the global meter provider.
func NewMetrics() (*Metrics, error) {
	m := otel.Meter("github.com/mycroblog/relay/internal/app/delivery")
	sends, err := m.Int64Counter("relay.delivery.sends", metric.WithDescription("Records sent to participants, by form and outcome"))
	if err != nil {
		return nil, err
	}
	givenUp, err := m.Int64Counter("relay.delivery.given_up", metric.WithDescription("Deliveries given up, by reason"))
	if err != nil {
		return nil, err
	}
	lag, err := m.Int64Gauge("relay.delivery.lag", metric.WithDescription("Records of the log that the group furthest behind has not read"))
	if err != nil {
		return nil, err
	}
	out, err := m.Int64Gauge("relay.delivery.detached", metric.WithDescription("Participants that are out of their groups"))
	if err != nil {
		return nil, err
	}
	return &Metrics{sends: sends, gaveUp: givenUp, lag: lag, out: out}, nil
}

func (m *Metrics) sent(form delivery.Form, outcome string) {
	if m == nil {
		return
	}
	m.sends.Add(context.Background(), 1, metric.WithAttributes(attribute.String("form", string(form)), attribute.String("outcome", outcome)))
}

func (m *Metrics) givenUp(reason Reason, n int64) {
	if m == nil {
		return
	}
	m.gaveUp.Add(context.Background(), n, metric.WithAttributes(attribute.String("reason", string(reason))))
}

// behind tells how far the deliveries are behind the log. Every process tells the same of the shared state: a view of
// several takes one of them, not their sum.
func (m *Metrics) behind(ctx context.Context, ov Overview, ts Targets, tails map[int]int64) {
	if m == nil {
		return
	}
	var lag int64
	for g := range delivery.AllGroups {
		if len(ts.Serving(g)) == 0 {
			continue
		}
		lag = max(lag, Lag(ov, tails, g))
	}
	m.lag.Record(ctx, lag)
	m.out.Record(ctx, int64(len(ov.Detached)))
}

// Lag is how many records of the log a group has not read.
func Lag(ov Overview, tails map[int]int64, group int) (n int64) {
	for p, tail := range tails {
		n += max(tail-ov.Positions[[2]int{group, p}], 0)
	}
	return n
}
