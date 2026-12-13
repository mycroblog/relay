// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
)

// ErrKey is wrapped by the errors of keys that cannot be read or used.
var ErrKey = errors.New("unusable key")

// minRSABits is the smallest RSA key accepted from another server. Every implementation checked uses 2048.
const minRSABits = 2048

// ParsePublicKeyPEM reads the publicKeyPem of an actor: a PKIX public key, or a PKCS #1 RSA key.
func ParsePublicKeyPEM(s string) (crypto.PublicKey, error) {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, fmt.Errorf("%w: not PEM", ErrKey)
	}
	var k any
	var err error
	switch block.Type {
	case "PUBLIC KEY":
		k, err = x509.ParsePKIXPublicKey(block.Bytes)
	case "RSA PUBLIC KEY":
		k, err = x509.ParsePKCS1PublicKey(block.Bytes)
	default:
		return nil, fmt.Errorf("%w: a PEM block of type %q", ErrKey, block.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKey, err)
	}
	return checkPublic(k)
}

func checkPublic(k any) (crypto.PublicKey, error) {
	switch k := k.(type) {
	case *rsa.PublicKey:
		if k.N.BitLen() < minRSABits {
			return nil, fmt.Errorf("%w: an RSA key of %d bits", ErrKey, k.N.BitLen())
		}
		return k, nil
	case ed25519.PublicKey:
		return k, nil
	case *ecdsa.PublicKey:
		if k.Curve.Params().Name != "P-256" {
			return nil, fmt.Errorf("%w: an ECDSA key on %s", ErrKey, k.Curve.Params().Name)
		}
		return k, nil
	}
	return nil, fmt.Errorf("%w: a %T", ErrKey, k)
}

// ParsePrivateKeysPEM reads the relay's keys: one or more PEM blocks, PKCS #8 or PKCS #1. The first is the key in
// use; the rest are older keys kept while the relay changes keys (ADR-0005 §5, §6). The relay signs with RSA 2048
// (ADR-0005 §3): every implementation checked reads it, and not all read the others.
func ParsePrivateKeysPEM(b []byte) ([]*rsa.PrivateKey, error) {
	var keys []*rsa.PrivateKey
	seen := map[string]bool{}
	for {
		var block *pem.Block
		block, b = pem.Decode(b)
		if block == nil {
			break
		}
		k, err := parsePrivate(block)
		if err != nil {
			return nil, fmt.Errorf("the key %d: %w", len(keys)+1, err)
		}
		fp := Fingerprint(&k.PublicKey)
		if seen[fp] {
			return nil, fmt.Errorf("%w: the key %d is given twice", ErrKey, len(keys)+1)
		}
		seen[fp] = true
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no PEM block", ErrKey)
	}
	if len(bytes.TrimSpace(b)) > 0 {
		return nil, fmt.Errorf("%w: text after the last PEM block", ErrKey)
	}
	return keys, nil
}

func parsePrivate(block *pem.Block) (*rsa.PrivateKey, error) {
	var k any
	var err error
	switch block.Type {
	case "PRIVATE KEY":
		k, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		k, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	default:
		return nil, fmt.Errorf("%w: a PEM block of type %q", ErrKey, block.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKey, err)
	}
	r, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%w: the relay's key must be RSA, not %T", ErrKey, k)
	}
	if r.N.BitLen() != 2048 {
		return nil, fmt.Errorf("%w: the relay's RSA key must have 2048 bits, not %d (ADR-0005 §3)", ErrKey, r.N.BitLen())
	}
	if err := r.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKey, err)
	}
	return r, nil
}

// Fingerprint is the first 16 hexadecimal digits of the SHA-256 of a public key's SubjectPublicKeyInfo.
func Fingerprint(k crypto.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(k)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:8])
}

// KeyID is the ID of one of the relay's keys: its actor's URI with a fragment made from the key (ADR-0005 §5). A
// new key always has a new ID, so a receiver that remembers keys by ID never verifies with an old one.
func KeyID(actor string, k crypto.PublicKey) string { return actor + "#key-" + Fingerprint(k) }

// PublicKeyPEM is the PKIX PEM of a public key, as actors publish it.
func PublicKeyPEM(k crypto.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(k)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}
