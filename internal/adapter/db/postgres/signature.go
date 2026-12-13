// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mycroblog/relay/internal/adapter/db/postgres/signaturegen"
	app "github.com/mycroblog/relay/internal/app/signature"
	"github.com/mycroblog/relay/internal/domain/signature"
)

// SignatureStore is the store of the signature module.
type SignatureStore struct{ q *signaturegen.Queries }

var _ app.Store = SignatureStore{}

// Signature returns the store of the signature module.
func (d *DB) Signature() SignatureStore { return SignatureStore{signaturegen.New(d.Pool)} }

// RemoteKey implements app.Store.
func (s SignatureStore) RemoteKey(ctx context.Context, id string) (app.StoredKey, bool, error) {
	r, err := s.q.RemoteKey(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return app.StoredKey{}, false, nil
	}
	if err != nil {
		return app.StoredKey{}, false, err
	}
	return app.StoredKey{
		PublicKey: signature.PublicKey{ID: r.KeyID, Owner: r.Owner, Material: r.Material, Format: signature.Format(r.Format)},
		FetchedAt: r.FetchedAt.UTC(),
	}, true, nil
}

// PutRemoteKey implements app.Store.
func (s SignatureStore) PutRemoteKey(ctx context.Context, k app.StoredKey) error {
	return s.q.PutRemoteKey(ctx, signaturegen.PutRemoteKeyParams{
		KeyID: k.ID, Owner: k.Owner, Host: app.Host(k.ID), Format: string(k.Format), Material: k.Material,
		FetchedAt: k.FetchedAt.UTC(),
	})
}

// Scheme implements outbound.Schemes.
func (s SignatureStore) Scheme(ctx context.Context, host string) (signature.Scheme, error) {
	v, err := s.q.PeerScheme(ctx, host)
	if errors.Is(err, pgx.ErrNoRows) {
		return signature.Cavage, nil
	}
	return signature.Scheme(v), err
}

// Remember implements outbound.Schemes.
func (s SignatureStore) Remember(ctx context.Context, host string, scheme signature.Scheme) error {
	return s.q.SetPeerScheme(ctx, signaturegen.SetPeerSchemeParams{Host: host, Scheme: string(scheme)})
}
