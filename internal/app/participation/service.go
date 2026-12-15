// SPDX-License-Identifier: AGPL-3.0-only

package participation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	"github.com/mycroblog/relay/internal/domain/participation"
)

// ResponseDelay is how long a response waits before it is sent: a server may keep its Follow only after the
// relay's answer to it (seen in the interoperability tests). Provisional until phase 9.
const ResponseDelay = time.Second

// Fetcher gets ActivityPub documents.
type Fetcher interface {
	Fetch(ctx context.Context, url string) (outbound.Document, error)
}

// Service decides on participants and keeps the decisions.
type Service struct {
	Store Store
	Fetch Fetcher
	// Relay is the relay's actor and a source of fresh activity ids.
	Relay participation.Relay
	// Wake tells the responder that a response was reserved. It may be lost: the responder looks on its own too.
	Wake func()
	// Changed tells that a participant changed, so that what is kept of them is read again. It may be lost.
	Changed func()
}

// ErrBlocked means that the server's domain is blocked.
var ErrBlocked = errors.New("the domain is blocked")

// ErrInput means that what was asked is not valid.
var ErrInput = errors.New("not valid")

// ErrUnknown means that there is no participant at the host.
var ErrUnknown = errors.New("no such participant")

// Follow handles a Follow whose signature holds: actor is the actor that sent it, f the Follow.
func (s *Service) Follow(ctx context.Context, actor string, f participation.FollowActivity) (participation.Participant, error) {
	doc, err := s.Fetch.Fetch(ctx, actor)
	if err != nil {
		return participation.Participant{}, fmt.Errorf("the actor %s: %w", actor, err)
	}
	a, err := participation.ParseActor(doc.Body)
	if err != nil {
		return participation.Participant{}, err
	}
	if a.ID != actor {
		return participation.Participant{}, fmt.Errorf("%w: %s is %s", participation.ErrDocument, actor, a.ID)
	}
	host := Host(actor)
	if err := s.notBlocked(ctx, host); err != nil {
		return participation.Participant{}, err
	}
	settings, err := s.Store.Settings(ctx)
	if err != nil {
		return participation.Participant{}, err
	}
	return s.update(ctx, host, func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		return participation.OnFollow(s.Relay, cur, a, f, settings.JoinMode)
	})
}

// Undo handles an Undo of a Follow. It changes nothing unless it names the Follow that joined (FR-105).
func (s *Service) Undo(ctx context.Context, actor, followID string) error {
	_, err := s.update(ctx, Host(actor), func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		if cur == nil || cur.Actor != actor {
			return participation.Participant{}, nil, errUnchanged
		}
		next, rs, changed := participation.OnUndo(s.Relay, *cur, followID)
		if !changed {
			return participation.Participant{}, nil, errUnchanged
		}
		return next, rs, nil
	})
	return ignoreUnchanged(err)
}

// FollowBackAnswered handles a server's Accept or Reject of the relay's follow-back.
func (s *Service) FollowBackAnswered(ctx context.Context, actor, followID string, accepted bool) error {
	_, err := s.update(ctx, Host(actor), func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		if cur == nil || cur.Actor != actor {
			return participation.Participant{}, nil, errUnchanged
		}
		next, ok := participation.FollowBackAnswered(*cur, followID, accepted)
		if !ok {
			return participation.Participant{}, nil, errUnchanged
		}
		return next, nil, nil
	})
	return ignoreUnchanged(err)
}

// Approve is the operator's approval.
func (s *Service) Approve(ctx context.Context, host string) (participation.Participant, error) {
	ctx = kernel.Doing(ctx, "participant.approve")
	if err := s.notBlocked(ctx, host); err != nil {
		return participation.Participant{}, err
	}
	return s.update(ctx, host, existing(func(p participation.Participant) (participation.Participant, []participation.Response, error) {
		return participation.Approve(s.Relay, p)
	}))
}

// Refuse is the operator's rejection or revocation.
func (s *Service) Refuse(ctx context.Context, host string) (participation.Participant, error) {
	ctx = kernel.Doing(ctx, "participant.refuse")
	return s.update(ctx, host, existing(func(p participation.Participant) (participation.Participant, []participation.Response, error) {
		return participation.Refuse(s.Relay, p)
	}))
}

// Pause is the operator's stop of the delivery.
func (s *Service) Pause(ctx context.Context, host string) (participation.Participant, error) {
	ctx = kernel.Doing(ctx, "participant.pause")
	return s.update(ctx, host, existing(func(p participation.Participant) (participation.Participant, []participation.Response, error) {
		next, err := participation.Pause(p)
		return next, nil, err
	}))
}

// PauseAutomatically stops the delivery to a participant that refuses everything: its participation is likely
// gone on its side. The operator is shown, and resumes it (ADR-0004 §5).
func (s *Service) PauseAutomatically(ctx context.Context, host string) (participation.Participant, error) {
	return s.update(ctx, host, existing(func(p participation.Participant) (participation.Participant, []participation.Response, error) {
		next, err := participation.PauseAuto(p)
		return next, nil, err
	}))
}

// Resume takes back a stop.
func (s *Service) Resume(ctx context.Context, host string) (participation.Participant, error) {
	ctx = kernel.Doing(ctx, "participant.resume")
	return s.update(ctx, host, existing(func(p participation.Participant) (participation.Participant, []participation.Response, error) {
		next, err := participation.Resume(p)
		return next, nil, err
	}))
}

// SetCondition puts a participant's own condition on the posts it takes (FR-232). It applies to what is sent from
// then on (ADR-0008 §5); an empty condition takes it away.
func (s *Service) SetCondition(ctx context.Context, host string, c filter.Condition) error {
	ctx = kernel.Doing(ctx, "participant.condition")
	found, err := s.Store.SetCondition(ctx, host, c.Normalized())
	if err != nil {
		return err
	}
	if !found {
		return ErrUnknown
	}
	if s.Changed != nil {
		s.Changed()
	}
	return nil
}

// Block blocks a domain and its subdomains, and refuses the participants under it (ADR-0006 §3).
func (s *Service) Block(ctx context.Context, domain, reason string) error {
	d := participation.NormalizeDomain(domain)
	if d == "" {
		return fmt.Errorf("%w: an empty domain", ErrInput)
	}
	if err := s.Store.AddBlock(kernel.Doing(ctx, "block.add"), d, reason); err != nil {
		return err
	}
	all, err := s.Store.Participants(ctx, "")
	if err != nil {
		return err
	}
	for _, r := range all {
		if !participation.Blocked(r.Host, []string{d}) || (r.Approval != participation.Pending && r.Approval != participation.Accepted) {
			continue
		}
		if _, err := s.Refuse(ctx, r.Host); err != nil && !errors.Is(err, participation.ErrState) {
			return err
		}
	}
	return nil
}

// Unblock removes a block. The participants refused by it stay refused (ADR-0006 §3).
func (s *Service) Unblock(ctx context.Context, domain string) (bool, error) {
	return s.Store.RemoveBlock(kernel.Doing(ctx, "block.remove"), participation.NormalizeDomain(domain))
}

// PutSettings changes how the relay takes new servers and presents its actor.
func (s *Service) PutSettings(ctx context.Context, v Settings) error {
	if v.JoinMode != participation.ByApproval && v.JoinMode != participation.Open {
		return fmt.Errorf("%w: join mode %q", ErrInput, v.JoinMode)
	}
	if len(v.DisplayName) > 200 || len(v.Summary) > 5000 {
		return fmt.Errorf("%w: a display name of at most 200 bytes and a summary of at most 5000", ErrInput)
	}
	return s.Store.PutSettings(kernel.Doing(ctx, "settings.put"), v)
}

// Blocked reports whether the host is under a blocked domain.
func (s *Service) Blocked(ctx context.Context, host string) (bool, error) {
	blocks, err := s.Store.Blocks(ctx)
	if err != nil {
		return false, err
	}
	return participation.Blocked(host, blocks), nil
}

func (s *Service) notBlocked(ctx context.Context, host string) error {
	blocked, err := s.Blocked(ctx, host)
	if err != nil {
		return err
	}
	if blocked {
		return fmt.Errorf("%w: %s", ErrBlocked, host)
	}
	return nil
}

var errUnchanged = errors.New("unchanged")

func ignoreUnchanged(err error) error {
	if errors.Is(err, errUnchanged) {
		return nil
	}
	return err
}

func existing(f func(participation.Participant) (participation.Participant, []participation.Response, error)) Change {
	return func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		if cur == nil || cur.Approval == participation.Left {
			return participation.Participant{}, nil, ErrUnknown
		}
		return f(*cur)
	}
}

func (s *Service) update(ctx context.Context, host string, c Change) (participation.Participant, error) {
	if host == "" {
		return participation.Participant{}, ErrUnknown
	}
	reserved := false
	p, err := s.Store.Update(ctx, host, ResponseDelay, func(cur *participation.Participant) (participation.Participant, []participation.Response, error) {
		next, rs, err := c(cur)
		reserved = len(rs) > 0
		return next, rs, err
	})
	if err == nil && reserved && s.Wake != nil {
		s.Wake()
	}
	if err == nil && s.Changed != nil {
		s.Changed()
	}
	return p, err
}

// Host is the host of an actor URI, in lower case.
func Host(uri string) string { return hostOf(uri) }

// FollowFrom reads a Follow as it arrived.
func FollowFrom(raw []byte) (participation.FollowActivity, error) {
	var f struct {
		ID     string          `json:"id"`
		Type   string          `json:"type"`
		Object json.RawMessage `json:"object"`
	}
	if err := json.Unmarshal(raw, &f); err != nil || f.Type != "Follow" || f.ID == "" {
		return participation.FollowActivity{}, fmt.Errorf("%w: not a Follow with an id", participation.ErrDocument)
	}
	return participation.FollowActivity{ID: f.ID, Object: URI(f.Object), Raw: raw}, nil
}
