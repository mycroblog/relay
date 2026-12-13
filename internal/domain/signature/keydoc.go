// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"crypto"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// PublicKey is another server's key as its owner published it.
type PublicKey struct {
	ID    string
	Owner string // the actor that holds the key
	// Material is the key as published: a PEM, or a publicKeyMultibase.
	Material string
	Format   Format
}

// Format is the form of a key's material.
type Format string

// The formats.
const (
	PEM      Format = "pem"      // publicKey.publicKeyPem
	Multikey Format = "multikey" // assertionMethod[].publicKeyMultibase (FEP-521a)
)

// Parse reads the key's material.
func (k PublicKey) Parse() (crypto.PublicKey, error) {
	switch k.Format {
	case PEM:
		return ParsePublicKeyPEM(k.Material)
	case Multikey:
		return ParseMultikey(k.Material)
	}
	return nil, fmt.Errorf("%w: the format %q", ErrKey, k.Format)
}

// ErrNoKey is returned when a document does not publish the key that was looked for.
var ErrNoKey = errors.New("the document does not publish the key")

// FoundKey is a key read from the document that its ID led to.
type FoundKey struct {
	PublicKey
	// Confirmed is true when the document is the owner's actor, which lists the key. Otherwise the document
	// is the key alone, and the owner's actor must be fetched to confirm it (ADR-0005 §2).
	Confirmed bool
}

// FindKey reads the key keyID from the document that keyID led to: the owner's actor (Mastodon, Misskey,
// GoToSocial, Akkoma), or a document of the key alone. The owner must be on the key's host (ADR-0005 §1).
func FindKey(doc []byte, keyID string) (FoundKey, error) {
	var d document
	if err := json.Unmarshal(doc, &d); err != nil {
		return FoundKey{}, fmt.Errorf("%w: %w", ErrKey, err)
	}
	var found FoundKey
	switch {
	case d.ID == keyID && d.PEM != "":
		// A document of the key alone.
		found = FoundKey{PublicKey: PublicKey{ID: keyID, Owner: d.Owner, Material: d.PEM, Format: PEM}}
	default:
		k, ok := d.key(keyID)
		if !ok {
			return FoundKey{}, ErrNoKey
		}
		found = FoundKey{PublicKey: k, Confirmed: k.Owner == d.ID}
	}
	if found.Owner == "" {
		return FoundKey{}, fmt.Errorf("%w: the key has no owner", ErrKey)
	}
	if !SameHost(found.Owner, keyID) {
		return FoundKey{}, fmt.Errorf("%w: the key %s is owned by %s", ErrKey, keyID, found.Owner)
	}
	if _, err := found.Parse(); err != nil {
		return FoundKey{}, err
	}
	return found, nil
}

// ConfirmKey checks that the owner's actor document lists the key, and returns the key as the actor lists it.
func ConfirmKey(actor []byte, k PublicKey) (PublicKey, error) {
	var d document
	if err := json.Unmarshal(actor, &d); err != nil {
		return PublicKey{}, fmt.Errorf("%w: %w", ErrKey, err)
	}
	if d.ID != k.Owner {
		return PublicKey{}, fmt.Errorf("%w: the owner's document is %s, not %s", ErrKey, d.ID, k.Owner)
	}
	listed, ok := d.key(k.ID)
	if !ok || listed.Owner != k.Owner {
		return PublicKey{}, fmt.Errorf("%w: %s does not list %s", ErrNoKey, k.Owner, k.ID)
	}
	if listed.Material != "" && normalize(listed.Material) != normalize(k.Material) {
		return PublicKey{}, fmt.Errorf("%w: %s lists another key under %s", ErrKey, k.Owner, k.ID)
	}
	return k, nil
}

func normalize(s string) string { return strings.Join(strings.Fields(s), "") }

// document is the part of an actor or a key document that the keys are read from.
type document struct {
	ID              string          `json:"id"`
	Owner           string          `json:"owner"`
	PEM             string          `json:"publicKeyPem"`
	PublicKey       json.RawMessage `json:"publicKey"`
	AssertionMethod json.RawMessage `json:"assertionMethod"`
}

type keyObject struct {
	ID         string `json:"id"`
	Owner      string `json:"owner"`
	Controller string `json:"controller"`
	PEM        string `json:"publicKeyPem"`
	Multibase  string `json:"publicKeyMultibase"`
}

// objects reads a property that is one object or an array of them; strings (bare references) are skipped.
func objects(raw json.RawMessage) []keyObject {
	if len(raw) == 0 {
		return nil
	}
	var one keyObject
	if json.Unmarshal(raw, &one) == nil {
		return []keyObject{one}
	}
	var many []json.RawMessage
	if json.Unmarshal(raw, &many) != nil {
		return nil
	}
	var out []keyObject
	for _, m := range many {
		var o keyObject
		if json.Unmarshal(m, &o) == nil {
			out = append(out, o)
		}
	}
	return out
}

func (d document) key(id string) (PublicKey, bool) {
	for _, o := range objects(d.PublicKey) {
		if o.ID == id && o.PEM != "" {
			owner := o.Owner
			if owner == "" {
				owner = d.ID
			}
			return PublicKey{ID: id, Owner: owner, Material: o.PEM, Format: PEM}, true
		}
	}
	for _, o := range objects(d.AssertionMethod) {
		if o.ID == id && o.Multibase != "" {
			owner := o.Controller
			if owner == "" {
				owner = d.ID
			}
			return PublicKey{ID: id, Owner: owner, Material: o.Multibase, Format: Multikey}, true
		}
	}
	return PublicKey{}, false
}

// SameHost reports whether two URIs are https URIs on the same host.
func SameHost(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	return err1 == nil && err2 == nil && ua.Scheme == "https" && ub.Scheme == "https" && ua.Host != "" &&
		strings.EqualFold(ua.Host, ub.Host)
}

// DocumentURL is the URL to fetch for a key ID: the ID without its fragment.
func DocumentURL(keyID string) string {
	u, _, _ := strings.Cut(keyID, "#")
	return u
}
