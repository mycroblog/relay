// SPDX-License-Identifier: AGPL-3.0-only

package intake

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/mycroblog/relay/internal/app/recordlog"
	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
)

// The times of the intake. Provisional until phase 9 (project/plan/implementation.md).
const (
	// Hold is how long a claim holds an activity: longer than taking it lasts, short enough that the sender's
	// next try finds it free when the process that held it stopped (behavior.md §3).
	Hold = 30 * time.Second
	// KeepMargin is how much longer than the log the intake remembers what it took (ADR-0011 §2).
	KeepMargin = 24 * time.Hour
	// SettingsTTL is how long a process uses the settings it read (ADR-0002 §7).
	SettingsTTL = 5 * time.Second
	// RetryBusy and RetryFull are the Retry-After of the refusals with 503.
	RetryBusy = Hold
	RetryFull = 5 * time.Minute
)

var (
	// ErrBusy means that another request holds the same activity: the sender tries again later (ADR-0011 §4).
	ErrBusy = errors.New("the activity is being taken")
	// ErrFull means that the log reached the operator's limit (ADR-0011 §4).
	ErrFull = errors.New("the log is full")
)

// Outcome is what became of an activity that the intake did not refuse.
type Outcome struct {
	Duplicate bool          // it was taken before
	Drop      intake.Drop   // why it is not relayed; empty when it was taken
	Record    kernel.Record // the record appended, when it was taken
}

// Service takes activities into the log.
type Service struct {
	Store Store
	Log   recordlog.Log
	// Authors checks the author's signatures in an activity from the host (ADR-0005 §4).
	Authors func(ctx context.Context, body []byte, host string) kernel.Signatures
	// Blocked tells whether a domain is blocked (FR-107).
	Blocked func(ctx context.Context, host string) (bool, error)
	// Wake tells the delivery that the log has more; nil for none. It may be lost (ADR-0002 §7).
	Wake    func()
	Logger  *slog.Logger
	Metrics *Metrics

	mu       sync.Mutex
	settings Settings
	readAt   time.Time
}

// Metrics count what the intake does with the activities, by outcome and reason (ADR-0013 §4).
type Metrics struct{ activities metric.Int64Counter }

// NewMetrics makes the instruments from the global meter provider.
func NewMetrics() (*Metrics, error) {
	c, err := otel.Meter("github.com/mycroblog/relay/internal/app/intake").Int64Counter("relay.intake.activities",
		metric.WithDescription("Activities from participants, by outcome and reason"))
	if err != nil {
		return nil, err
	}
	return &Metrics{activities: c}, nil
}

// Count counts an activity: outcome is taken, duplicate, dropped or refused; reason names the drop or refusal.
func (m *Metrics) Count(ctx context.Context, outcome, reason string) {
	if m == nil {
		return
	}
	m.activities.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome), attribute.String("reason", reason)))
}

// Settings returns the settings, read again when the process read them more than SettingsTTL ago.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.readAt.IsZero() && time.Since(s.readAt) < SettingsTTL {
		return s.settings, nil
	}
	v, err := s.Store.Settings(ctx)
	if err != nil {
		return Settings{}, err
	}
	s.settings, s.readAt = v, time.Now()
	return v, nil
}

// ErrSettings means that the settings are not valid.
var ErrSettings = errors.New("the settings are not valid")

// PutSettings changes the settings: the relay's condition, how long the log and the history of posts are kept, and
// the size at which the intake refuses.
func (s *Service) PutSettings(ctx context.Context, v Settings) error {
	if v.Retention < time.Hour || v.AttributeRetention < time.Hour || v.LogLimit < 0 {
		return fmt.Errorf("%w: retentions of an hour at least, and a limit of 0 or more", ErrSettings)
	}
	v.Condition = v.Condition.Normalized()
	if err := s.Store.PutSettings(kernel.Doing(ctx, "settings.put"), v); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings, s.readAt = v, time.Now()
	return nil
}

// Retention returns how long the log keeps records (ADR-0002 §8).
func (s *Service) Retention(ctx context.Context) (time.Duration, error) {
	v, err := s.Settings(ctx)
	return v.Retention, err
}

// Take takes an activity from a participant (behavior.md §3, steps 4 to 7): once, unless it is dropped. The
// HTTP signature was checked before. The errors are intake.ErrMalformed, ErrBusy, ErrFull, and those of the
// stores, after which the sender tries again.
func (s *Service) Take(ctx context.Context, body []byte, from intake.Sender) (Outcome, error) {
	d, drop, err := intake.Classify(body, from)
	if err != nil {
		s.Metrics.Count(ctx, "refused", "malformed")
		return Outcome{}, err
	}
	if drop != "" {
		s.Metrics.Count(ctx, "dropped", string(drop))
		return Outcome{Drop: drop}, nil
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return Outcome{}, err
	}

	token := rand.Text()
	claimed, err := s.Store.Claim(ctx, d.Activity, token, Hold)
	switch {
	case err != nil:
		return Outcome{}, err
	case claimed == Taken:
		s.Metrics.Count(ctx, "duplicate", "")
		return Outcome{Duplicate: true}, nil
	case claimed == Busy:
		s.Metrics.Count(ctx, "refused", "busy")
		return Outcome{}, ErrBusy
	}
	out, err := s.take(ctx, d, body, from, settings)
	if err != nil {
		if rerr := s.Store.Release(context.WithoutCancel(ctx), d.Activity, token); rerr != nil {
			s.Logger.WarnContext(ctx, "intake: a hold was not released; it ends by itself", "error", rerr)
		}
		return Outcome{}, err
	}
	return out, nil
}

// take judges and appends an activity that the caller holds.
func (s *Service) take(ctx context.Context, d intake.Decision, body []byte, from intake.Sender, settings Settings) (Outcome, error) {
	keep := settings.Retention + KeepMargin
	post, author := intake.Subjects(d)
	known, err := s.Store.Known(ctx, post, author)
	if err != nil {
		return Outcome{}, err
	}
	blocked := false
	if h := intake.Host(d.Object); h != "" && h != from.Host && s.Blocked != nil {
		if blocked, err = s.Blocked(ctx, h); err != nil {
			return Outcome{}, err
		}
	}
	if drop := intake.Decide(d, known, settings.Condition, blocked); drop != "" {
		// Remembered as taken, so that the same activity is not judged again.
		if err := s.Store.Settle(ctx, d.Activity, keep, nil); err != nil {
			return Outcome{}, err
		}
		s.Metrics.Count(ctx, "dropped", string(drop))
		return Outcome{Drop: drop}, nil
	}
	if settings.LogLimit > 0 {
		size, err := s.Log.Size(ctx)
		if err != nil {
			return Outcome{}, err
		}
		if size >= settings.LogLimit {
			s.Metrics.Count(ctx, "refused", "full")
			return Outcome{}, ErrFull
		}
	}

	sig := kernel.Signatures{LD: kernel.Absent, Proof: kernel.Absent}
	if s.Authors != nil {
		sig = s.Authors(ctx, body, from.Host)
	}
	rec := intake.Record(d, known, from.Host, sig, body)
	id, err := uuid.NewV7()
	if err != nil {
		return Outcome{}, err
	}
	rec.ID = id.String()
	appended, err := s.Log.Append(ctx, []kernel.Record{rec})
	if err != nil {
		return Outcome{}, fmt.Errorf("appending to the log: %w", err)
	}
	rec = appended[0]
	// The record is in the log: from here the sender gets a success. When the settling fails, the hold ends and a
	// try again appends the activity once more, which the receivers drop by its id (behavior.md §3).
	if err := s.Store.Settle(ctx, d.Activity, keep, intake.Marks(d)); err != nil {
		s.Logger.WarnContext(ctx, "intake: a taken activity was not settled", "record", rec.ID, "error", err)
	}
	s.Metrics.Count(ctx, "taken", string(rec.Kind))
	s.Logger.DebugContext(ctx, "intake: taken", "record", rec.ID, "kind", rec.Kind, "partition", rec.Partition, "position", rec.Position)
	if s.Wake != nil {
		s.Wake()
	}
	return Outcome{Record: rec}, nil
}
