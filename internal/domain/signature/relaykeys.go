// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"crypto/rsa"
	"errors"
)

// RelayKeys are the relay's own keys: the one in use, and the older ones kept while the relay changes keys
// (ADR-0005 §5).
type RelayKeys struct {
	current Signer
	older   []Signer
}

// NewRelayKeys names the keys after the actor (ADR-0005 §5). The first key is the one in use.
func NewRelayKeys(actor string, keys []*rsa.PrivateKey) (RelayKeys, error) {
	if len(keys) == 0 {
		return RelayKeys{}, errors.New("signature: the relay has no key")
	}
	r := RelayKeys{current: Signer{KeyID: KeyID(actor, &keys[0].PublicKey), Key: keys[0]}}
	for _, k := range keys[1:] {
		r.older = append(r.older, Signer{KeyID: KeyID(actor, &k.PublicKey), Key: k})
	}
	return r, nil
}

// Current is the key in use: the one the actor publishes.
func (r RelayKeys) Current() Signer { return r.current }

// Older are the keys kept until every participant has switched (ADR-0005 §5).
func (r RelayKeys) Older() []Signer { return r.older }

// ByID returns the key with the ID.
func (r RelayKeys) ByID(id string) (Signer, bool) {
	if r.current.KeyID == id {
		return r.current, true
	}
	for _, s := range r.older {
		if s.KeyID == id {
			return s, true
		}
	}
	return Signer{}, false
}
