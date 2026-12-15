// SPDX-License-Identifier: AGPL-3.0-only

package participation

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/participation"
)

// The pace of reading the participants' nodeinfo (ADR-0006 §6). Provisional until phase 9.
const (
	SoftwareInterval = 24 * time.Hour
	softwareIdle     = time.Minute
	softwareBatch    = 32
)

// SoftwareReader keeps what the participants run, from their nodeinfo (ADR-0006 §6). It is not used to decide
// whether a server may join.
type SoftwareReader struct {
	Store  Store
	Client outbound.Client
	Log    *slog.Logger
}

// Run reads the nodeinfo of the participants that are due, until ctx ends.
func (s *SoftwareReader) Run(ctx context.Context) {
	t := time.NewTicker(softwareIdle)
	defer t.Stop()
	for {
		s.ReadDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ReadDue reads the nodeinfo of the participants that are due. A server whose nodeinfo cannot be read is tried
// again after the interval: the attempt is recorded as a reading. What was read before stays, since what the
// server takes is looked up by it (ADR-0007 §4) and a server that is down for a while still runs the same.
func (s *SoftwareReader) ReadDue(ctx context.Context) {
	hosts, err := s.Store.SoftwareDue(ctx, SoftwareInterval, softwareBatch)
	if err != nil {
		s.Log.ErrorContext(ctx, "listing the participants due for nodeinfo", "error", err)
		return
	}
	for _, h := range hosts {
		sw, err := ReadNodeinfo(ctx, s.Client, h)
		if err != nil {
			s.Log.InfoContext(ctx, "nodeinfo unreadable", "host", h, "error", err)
			r, _, err := s.Store.Participant(ctx, h)
			if err != nil {
				s.Log.ErrorContext(ctx, "reading the software known", "host", h, "error", err)
				continue
			}
			sw = r.Software
		}
		if err := s.Store.SetSoftware(ctx, h, sw); err != nil {
			s.Log.ErrorContext(ctx, "keeping the software", "host", h, "error", err)
		}
	}
}

// ReadNodeinfo reads what a server says it runs.
func ReadNodeinfo(ctx context.Context, c outbound.Client, host string) (Software, error) {
	well, err := get(ctx, c, "https://"+host+"/.well-known/nodeinfo")
	if err != nil {
		return Software{}, err
	}
	href, err := participation.NodeinfoLink(well)
	if err != nil {
		return Software{}, err
	}
	doc, err := get(ctx, c, href)
	if err != nil {
		return Software{}, err
	}
	name, version, err := participation.ParseNodeinfo(doc)
	if err != nil {
		return Software{}, err
	}
	return Software{Name: name, Version: version}, nil
}

const nodeinfoMaxBody = 256 << 10

func get(ctx context.Context, c outbound.Client, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("Accept", "application/json")
	res, err := c.Do(ctx, outbound.Request{Purpose: outbound.Fetch, Method: http.MethodGet, URL: u, Header: h, MaxBody: nodeinfoMaxBody})
	if err != nil {
		return nil, err
	}
	if res.Status != http.StatusOK {
		return nil, &outbound.StatusError{Status: res.Status}
	}
	return res.Body, nil
}
