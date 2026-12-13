// SPDX-License-Identifier: AGPL-3.0-only

package participation_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/dbtest"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/participation"
	domain "github.com/mycroblog/relay/internal/domain/participation"
)

type answers struct {
	status []int
	err    error
	kinds  []string
}

func (a *answers) Post(_ context.Context, _ string, body []byte) (*outbound.Response, error) {
	a.kinds = append(a.kinds, string(body))
	if a.err != nil {
		return nil, a.err
	}
	s := a.status[0]
	if len(a.status) > 1 {
		a.status = a.status[1:]
	}
	h := http.Header{}
	if s == http.StatusTooManyRequests {
		h.Set("Retry-After", "120")
	}
	return &outbound.Response{Status: s, Header: h}, nil
}

func setup(t *testing.T, a *answers) (participation.Store, *participation.Responder) {
	t.Helper()
	db := dbtest.SQLite(t)
	if err := db.ApplySchema(t.Context(), dbtest.Logger(t), false); err != nil {
		t.Fatal(err)
	}
	s := db.Participation()
	return s, &participation.Responder{Store: s, Post: a, Now: time.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func join(t *testing.T, s participation.Store) {
	t.Helper()
	r := domain.Relay{Actor: "https://relay.example/actor", NewID: func() string { return "https://relay.example/activities/" + time.Now().String() }}
	a := domain.Actor{ID: "https://peer.example/actor", Type: "Application", SharedInbox: "https://peer.example/inbox"}
	if _, err := s.Update(t.Context(), "peer.example", 0, func(cur *domain.Participant) (domain.Participant, []domain.Response, error) {
		return domain.OnFollow(r, cur, a, domain.FollowActivity{ID: "f1", Object: domain.Public, Raw: []byte(`{}`)}, domain.Open)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResponderRetriesAndGivesUp(t *testing.T) {
	a := &answers{status: []int{http.StatusServiceUnavailable}}
	s, r := setup(t, a)
	join(t, s)
	if sent, err := r.SendOne(t.Context()); !sent || err != nil {
		t.Fatal(sent, err)
	}
	// Put back for later: nothing to send now.
	if sent, _ := r.SendOne(t.Context()); sent {
		t.Fatal("retried at once")
	}
	rec, _, _ := s.Participant(t.Context(), "peer.example")
	if rec.Delivery != domain.AwaitingAccept {
		t.Errorf("%+v", rec.Participant)
	}
}

func TestResponderDropsRefusedAndStale(t *testing.T) {
	a := &answers{status: []int{http.StatusForbidden}}
	s, r := setup(t, a)
	join(t, s)
	if sent, err := r.SendOne(t.Context()); !sent || err != nil {
		t.Fatal(sent, err)
	}
	rec, _, _ := s.Participant(t.Context(), "peer.example")
	if rec.LastResponseError == "" || rec.Delivery != domain.AwaitingAccept {
		t.Errorf("%+v", rec)
	}
	// A response of an older state is not sent.
	a.status = []int{http.StatusAccepted}
	join(t, s)
	if _, err := s.Update(t.Context(), "peer.example", 0, func(cur *domain.Participant) (domain.Participant, []domain.Response, error) {
		next, err := domain.Pause(*cur)
		next.Version++
		return next, nil, err
	}); err != nil {
		t.Fatal(err)
	}
	before := len(a.kinds)
	if sent, err := r.SendOne(t.Context()); !sent || err != nil {
		t.Fatal(sent, err)
	}
	if len(a.kinds) != before {
		t.Error("a stale response was sent")
	}
	// The outbound checks refuse the inbox: given up at once.
	a.err = outbound.ErrForbidden
	join(t, s)
	if sent, err := r.SendOne(t.Context()); !sent || err != nil || errors.Is(err, outbound.ErrForbidden) {
		t.Fatal(sent, err)
	}
	if sent, _ := r.SendOne(t.Context()); sent {
		t.Error("a forbidden response is retried")
	}
}
