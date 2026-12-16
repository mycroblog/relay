// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite"
	outboundadapter "github.com/mycroblog/relay/internal/adapter/outbound"
	appadmin "github.com/mycroblog/relay/internal/app/admin"
	"github.com/mycroblog/relay/internal/app/attribute"
	"github.com/mycroblog/relay/internal/app/delivery"
	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/participation"
	"github.com/mycroblog/relay/internal/app/recordlog"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/app/wake"
	deliverydomain "github.com/mycroblog/relay/internal/domain/delivery"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
	domain "github.com/mycroblog/relay/internal/domain/participation"
	"github.com/mycroblog/relay/internal/domain/signature"
	"github.com/mycroblog/relay/internal/interface/activitypub"
	"github.com/mycroblog/relay/internal/interface/adminapi"
	"github.com/mycroblog/relay/internal/interface/infopage"
	"github.com/mycroblog/relay/internal/interface/screen"
	"github.com/mycroblog/relay/internal/platform/config"
	"github.com/mycroblog/relay/web"
)

// appendBatch is the most records in one append to the log (ADR-0002 §4).
const appendBatch = 256

// stores are the modules' stores of the database, and its log.
type stores struct {
	keys          appsig.Store
	schemes       outbound.Schemes
	participation participation.Store
	intake        intake.Store
	log           recordlog.Log
	delivery      delivery.Store
	rotation      appsig.RotationStore
	attribute     attribute.Store
	admin         appadmin.Store
}

func storesOf(db Database) (stores, error) {
	switch d := db.(type) {
	case pg:
		s := d.Signature()
		return stores{keys: s, schemes: s, participation: d.Participation(), intake: d.Intake(), log: d.Log(), delivery: d.Delivery(), rotation: d.Rotation(),
			attribute: d.Attribute(), admin: d.Admin()}, nil
	case *sqlite.DB:
		s := d.Signature()
		return stores{keys: s, schemes: s, participation: d.Participation(), intake: d.Intake(), log: d.Log(), delivery: d.Delivery(), rotation: d.Rotation(),
			attribute: d.Attribute(), admin: d.Admin()}, nil
	}
	return stores{}, fmt.Errorf("process: a database of type %T", db)
}

// modules are the parts of the relay, put together.
type modules struct {
	client    *outboundadapter.Client
	activity  *activitypub.Handler
	responder *participation.Responder
	software  *participation.SoftwareReader
	sweeper   intake.Sweeper
	bell      bell
	directory *delivery.Directory
	worker    *delivery.Worker
	reserver  *delivery.Reserver
	patrol    *delivery.Patrol
	filler    *attribute.Filler
	rotation  *appsig.Rotation
	admin     *appadmin.Service
	adminAPI  *adminapi.API
	info      *infopage.Page
}

// outboundForTests changes how the outbound client connects, in the tests of this package only.
var outboundForTests func(*outboundadapter.Options)

func assemble(cfg *config.Config, log *slog.Logger, s stores, keys signature.RelayKeys, p *parts) (*modules, error) {
	now := func() time.Time { return time.Now().UTC() }
	options := outboundadapter.Options{
		UserAgent:    activitypub.SoftwareName + "/" + Version + " (+https://" + cfg.Host + "/)",
		AllowPrivate: cfg.AllowPrivateNetworks,
	}
	if outboundForTests != nil {
		outboundForTests(&options)
	}
	client := outboundadapter.New(options)
	var mu sync.RWMutex
	currentKeys := func() signature.RelayKeys { mu.RLock(); defer mu.RUnlock(); return keys }
	s.schemes = &outbound.CachedSchemes{Schemes: s.schemes}
	fetcher := &outbound.Fetcher{Client: client, Key: func() signature.Signer { return currentKeys().Current() }, Schemes: s.schemes, Now: now}
	// The key per host changes while the relay changes keys (ADR-0005 §5).
	rotation := &appsig.Rotation{Store: s.rotation, Keys: currentKeys, Host: cfg.Host, Logger: log}
	sender := &outbound.Sender{Client: client, Key: rotation.Key, Other: rotation.Other, Schemes: s.schemes, Now: now}
	rotation.Post = sender

	bell := p.bell
	relay := domain.Relay{
		Actor: "https://" + cfg.Host + "/actor",
		NewID: func() string { return "https://" + cfg.Host + "/activities/" + rand.Text() },
	}
	svc := &participation.Service{
		Store: s.participation, Fetch: fetcher, Relay: relay,
		Wake:    func() { bell.Wake(wake.Responses) },
		Changed: func() { bell.Tell(wake.Participation) },
	}
	verify := &appsig.Keys{Store: s.keys, Fetch: fetcher, Now: now}
	metrics, err := intake.NewMetrics()
	if err != nil {
		return nil, err
	}
	handler := &activitypub.Handler{
		Host: cfg.Host, Version: Version, Keys: currentKeys, Participation: svc, Verify: verify,
		Limits: p.limiter, Log: log,
	}
	handler.Intake = &intake.Service{
		Store: s.intake, Log: recordlog.NewBatcher(p.log, appendBatch), Blocked: svc.Blocked, Logger: log, Metrics: metrics,
		Authors: func(ctx context.Context, body []byte, host string) kernel.Signatures {
			return verify.VerifyAuthor(ctx, body, handler.Permit(host)).Signatures()
		},
	}
	if p.ingester == nil {
		handler.Intake.Wake = p.took // with an inlet, the ingester tells once the record is in the log
	}
	rotation.Actor = handler.ActorDocument
	directory := &delivery.Directory{Load: targets(s.participation)}
	deliveryMetrics, err := delivery.NewMetrics()
	if err != nil {
		return nil, err
	}
	worker := &delivery.Worker{
		Store: s.delivery, Log: p.log, Targets: directory.Targets, Post: sender, Slots: p.slots,
		Relay: deliverydomain.Relay{Actor: relay.Actor, Followers: "https://" + cfg.Host + "/followers", Host: cfg.Host},
		Pause: func(ctx context.Context, host string) error {
			_, err := svc.PauseAutomatically(ctx, host)
			return err
		},
		Retention: handler.Intake.Retention, Logger: log, Metrics: deliveryMetrics, Now: now,
		Condition:  relayCondition(s.intake),
		Attributes: s.attribute,
	}
	filler := &attribute.Filler{
		Store: s.attribute, Log: p.log,
		Fetch: func(ctx context.Context, uri string) ([]byte, error) {
			d, err := fetcher.Fetch(ctx, uri)
			return d.Body, err
		},
		InUse: func(ctx context.Context) (bool, error) {
			c, err := relayCondition(s.intake)(ctx)
			if err != nil || !c.Empty() {
				return true, err
			}
			ts, err := directory.Targets(ctx)
			for _, t := range ts {
				if t.Member() && t.Conditioned() {
					return true, err
				}
			}
			return false, err
		},
		Retention: func(ctx context.Context) (time.Duration, error) {
			st, err := s.intake.Settings(ctx)
			return st.AttributeRetention, err
		},
		Filled: func() { bell.Wake(wake.Records) },
		Logger: log,
	}
	operations := &appadmin.Service{
		Store: s.admin, Host: cfg.Host, Origin: "https://" + cfg.Host, Client: client, LookupTXT: net.DefaultResolver.LookupTXT,
		Participant: func(ctx context.Context, host string) (domain.Approval, bool, error) {
			r, found, err := s.participation.Participant(ctx, host)
			return r.Approval, found, err
		},
		Logger: log,
	}
	if o := cfg.OIDC; o.Issuer != "" {
		operations.OIDC = &appadmin.OIDC{Issuer: o.Issuer, ClientID: o.ClientID, ClientSecret: o.ClientSecret,
			HTTP: &http.Client{Timeout: oidcTimeout}}
	}
	if err := operations.Init(); err != nil {
		return nil, err
	}
	return &modules{
		admin: operations,
		adminAPI: &adminapi.API{
			Admin: operations, Participation: svc, Intake: handler.Intake, Delivery: &delivery.Admin{Store: s.delivery, Log: p.log},
			Rotation: rotation, Origin: operations.Origin, Screen: screen.Path, Logger: log,
			Sources: []appadmin.Source{
				{Module: appadmin.Module, List: s.admin.Changes},
				{Module: participation.Module, List: s.participation.Changes},
				{Module: intake.Module, List: s.intake.Changes},
				{Module: delivery.Module, List: s.delivery.Changes},
				{Module: appsig.Module, List: s.rotation.Changes},
			},
		},
		info:     &infopage.Page{Host: cfg.Host, Contact: cfg.Contact, Participation: s.participation, Intake: s.intake, Logger: log},
		client:   client,
		activity: handler,
		sweeper:  intake.Sweeper{Store: s.intake, Logger: log},
		responder: &participation.Responder{Store: s.participation, Post: sender, Now: now, Log: log,
			Changed: func() { bell.Tell(wake.Participation) }},
		software:  &participation.SoftwareReader{Store: s.participation, Client: client, Log: log},
		bell:      bell,
		directory: directory,
		worker:    worker,
		reserver:  &delivery.Reserver{Worker: worker},
		patrol: &delivery.Patrol{Store: s.delivery, Log: p.log, Targets: directory.Targets,
			Retention: handler.Intake.Retention, Filled: s.attribute.Filled, Logger: log,
			Sweeps: []func(context.Context) error{
				func(ctx context.Context) error {
					if p.ingester == nil {
						return nil
					}
					return p.ingester.Sweep(ctx)
				},
				filler.Trim,
				s.admin.Sweep,
				func(ctx context.Context) error {
					// A move matters while the records taken before it may still be delivered.
					keep, err := handler.Intake.Retention(ctx)
					if err != nil {
						return err
					}
					return s.participation.ForgetMoves(ctx, keep+movesMargin)
				},
			}},
		filler:   filler,
		rotation: rotation,
	}, nil
}

// oidcTimeout bounds a request to the operators' OIDC provider.
const oidcTimeout = 15 * time.Second

// movesMargin is how long a move between groups is kept after the log's retention.
const movesMargin = time.Hour

// relayCondition reads the relay's condition (FR-231).
func relayCondition(store intake.Store) func(context.Context) (filter.Condition, error) {
	return func(ctx context.Context) (filter.Condition, error) {
		st, err := store.Settings(ctx)
		return st.Condition.Normalized(), err
	}
}

// inboxes returns the participants that take the delivery, with their inboxes: those a change of keys tells.
func inboxes(store participation.Store) func(context.Context) (map[string]string, error) {
	return func(ctx context.Context) (map[string]string, error) {
		recs, err := store.Participants(ctx, domain.Accepted)
		out := make(map[string]string, len(recs))
		for _, r := range recs {
			out[r.Host] = r.Inbox
		}
		return out, err
	}
}

// targets reads the participants as the delivery sees them: what each takes from the software it runs (ADR-0007
// §4), and when the delivery to it started.
func targets(store participation.Store) func(context.Context) (delivery.Targets, error) {
	return func(ctx context.Context) (delivery.Targets, error) {
		recs, err := store.Participants(ctx, "")
		if err != nil {
			return nil, err
		}
		ts := make(delivery.Targets, len(recs))
		for _, r := range recs {
			t := delivery.Target{Host: r.Host, Inbox: r.Inbox, Caps: deliverydomain.CapabilitiesOf(r.Software.Name, r.Software.Version)}
			if r.Approval == domain.Accepted {
				t.Since, t.Sending = r.DeliveringSince, r.Delivery == domain.Delivering
			}
			t.Condition = r.Condition.Normalized()
			for _, m := range r.Moves {
				t.Moves = append(t.Moves, delivery.Move{At: m.At, Conditioned: m.Conditioned})
			}
			ts[r.Host] = t
		}
		return ts, nil
	}
}

// routes registers the entrances of the roles the process takes.
func (m *modules) routes(cfg *config.Config, mux *http.ServeMux) {
	if cfg.Has(config.RoleIntake) {
		m.activity.Register(mux)
	}
	if cfg.Has(config.RoleAdmin) {
		m.adminAPI.Register(mux)
		screen.Register(mux, web.Dist())
		m.info.Register(mux)
	}
}
