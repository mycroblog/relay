// SPDX-License-Identifier: AGPL-3.0-only

package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mycroblog/relay/internal/adapter/db/sqlite/signaturegen"
	app "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// timeFormat is how times are kept: RFC 3339 in UTC with milliseconds, which sorts as text.
const timeFormat = "2006-01-02T15:04:05.000Z"

func formatTime(t time.Time) string { return t.UTC().Format(timeFormat) }

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("sqlite: a time %q: %w", s, err)
	}
	return t.UTC(), nil
}

// SignatureStore is the store of the signature module.
type SignatureStore struct{ read, write *signaturegen.Queries }

var _ app.Store = SignatureStore{}

// Signature returns the store of the signature module.
func (d *DB) Signature() SignatureStore {
	return SignatureStore{signaturegen.New(d.Read), signaturegen.New(d.Write)}
}

// RemoteKey implements app.Store.
func (s SignatureStore) RemoteKey(ctx context.Context, id string) (app.StoredKey, bool, error) {
	r, err := s.read.RemoteKey(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return app.StoredKey{}, false, nil
	}
	if err != nil {
		return app.StoredKey{}, false, err
	}
	at, err := parseTime(r.FetchedAt)
	if err != nil {
		return app.StoredKey{}, false, err
	}
	return app.StoredKey{
		PublicKey: signature.PublicKey{ID: r.KeyID, Owner: r.Owner, Material: r.Material, Format: signature.Format(r.Format)},
		FetchedAt: at,
	}, true, nil
}

// PutRemoteKey implements app.Store.
func (s SignatureStore) PutRemoteKey(ctx context.Context, k app.StoredKey) error {
	return s.write.PutRemoteKey(ctx, signaturegen.PutRemoteKeyParams{
		KeyID: k.ID, Owner: k.Owner, Host: app.Host(k.ID), Format: string(k.Format), Material: k.Material,
		FetchedAt: formatTime(k.FetchedAt),
	})
}

// Scheme implements outbound.Schemes.
func (s SignatureStore) Scheme(ctx context.Context, host string) (signature.Scheme, error) {
	v, err := s.read.PeerScheme(ctx, host)
	if errors.Is(err, sql.ErrNoRows) {
		return signature.Cavage, nil
	}
	return signature.Scheme(v), err
}

// Remember implements outbound.Schemes.
func (s SignatureStore) Remember(ctx context.Context, host string, scheme signature.Scheme) error {
	return s.write.SetPeerScheme(ctx, signaturegen.SetPeerSchemeParams{Host: host, Scheme: string(scheme)})
}
