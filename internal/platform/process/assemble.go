// SPDX-License-Identifier: AGPL-3.0-only

package process

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite"
	limitsadapter "github.com/mycroblog/relay/internal/adapter/limits"
	outboundadapter "github.com/mycroblog/relay/internal/adapter/outbound"
	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/app/participation"
	appsig "github.com/mycroblog/relay/internal/app/signature"
	domain "github.com/mycroblog/relay/internal/domain/participation"
	"github.com/mycroblog/relay/internal/domain/signature"
	"github.com/mycroblog/relay/internal/interface/activitypub"
	"github.com/mycroblog/relay/internal/platform/config"
)

// stores are the modules' stores of the database.
type stores struct {
	keys          appsig.Store
	schemes       outbound.Schemes
	participation participation.Store
}

func storesOf(db Database) (stores, error) {
	switch d := db.(type) {
	case pg:
		s := d.Signature()
		return stores{keys: s, schemes: s, participation: d.Participation()}, nil
	case *sqlite.DB:
		s := d.Signature()
		return stores{keys: s, schemes: s, participation: d.Participation()}, nil
	}
	return stores{}, fmt.Errorf("process: a database of type %T", db)
}

// modules are the parts of the relay, put together.
type modules struct {
	client    *outboundadapter.Client
	activity  *activitypub.Handler
	responder *participation.Responder
	software  *participation.SoftwareReader
	wake      chan struct{}
}

func assemble(cfg *config.Config, log *slog.Logger, db Database, keys signature.RelayKeys) (*modules, error) {
	s, err := storesOf(db)
	if err != nil {
		return nil, err
	}
	now := func() time.Time { return time.Now().UTC() }
	client := outboundadapter.New(outboundadapter.Options{
		UserAgent:    activitypub.SoftwareName + "/" + Version + " (+https://" + cfg.Host + "/)",
		AllowPrivate: cfg.AllowPrivateNetworks,
	})
	var mu sync.RWMutex
	currentKeys := func() signature.RelayKeys { mu.RLock(); defer mu.RUnlock(); return keys }
	fetcher := &outbound.Fetcher{Client: client, Key: func() signature.Signer { return currentKeys().Current() }, Schemes: s.schemes, Now: now}
	// The key per host changes while the relay changes keys (ADR-0005 §5); until then, the current one.
	sender := &outbound.Sender{Client: client, Key: func(string) signature.Signer { return currentKeys().Current() }, Schemes: s.schemes, Now: now}

	wake := make(chan struct{}, 1)
	relay := domain.Relay{
		Actor: "https://" + cfg.Host + "/actor",
		NewID: func() string { return "https://" + cfg.Host + "/activities/" + rand.Text() },
	}
	svc := &participation.Service{
		Store: s.participation, Fetch: fetcher, Relay: relay,
		Wake: func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		},
	}
	verify := &appsig.Keys{Store: s.keys, Fetch: fetcher, Now: now}
	return &modules{
		client: client,
		activity: &activitypub.Handler{
			Host: cfg.Host, Version: Version, Keys: currentKeys, Participation: svc, Verify: verify,
			Limits: &limitsadapter.Memory{}, Log: log,
		},
		responder: &participation.Responder{Store: s.participation, Post: sender, Now: now, Log: log},
		software:  &participation.SoftwareReader{Store: s.participation, Client: client, Log: log},
		wake:      wake,
	}, nil
}

// routes registers the entrances of the roles the process takes.
func (m *modules) routes(cfg *config.Config, mux *http.ServeMux) {
	if cfg.Has(config.RoleIntake) {
		m.activity.Register(mux)
	}
}
