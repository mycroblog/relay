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
	return &Metrics{sends: sends, gaveUp: givenUp}, nil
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
