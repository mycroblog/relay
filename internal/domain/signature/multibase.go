// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"crypto"
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
)

const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// maxMultibase bounds what is decoded: an ML-DSA-44 signature, the largest thing FEP-8b32 carries, is 2420
// bytes.
const maxMultibase = 4 << 10

// decodeMultibase decodes a multibase string in base58btc (z), which eddsa-jcs-2022 uses, or base64url without
// padding (u), which mldsa44-jcs-2024 uses.
func decodeMultibase(s string) ([]byte, error) {
	if len(s) > maxMultibase {
		return nil, errors.New("multibase: too long")
	}
	if len(s) < 2 {
		return nil, errors.New("multibase: empty")
	}
	switch s[0] {
	case 'u':
		return base64.RawURLEncoding.Strict().DecodeString(s[1:])
	case 'z':
		return decodeBase58(s[1:])
	}
	return nil, fmt.Errorf("multibase: the base %q", s[0])
}

func decodeBase58(s string) ([]byte, error) {
	n := new(big.Int)
	radix := big.NewInt(58)
	for i := range len(s) {
		d := -1
		for j := range len(base58Alphabet) {
			if base58Alphabet[j] == s[i] {
				d = j
				break
			}
		}
		if d < 0 {
			return nil, fmt.Errorf("multibase: %q is not base58", s[i])
		}
		n.Mul(n, radix)
		n.Add(n, big.NewInt(int64(d)))
	}
	zeros := 0
	for zeros < len(s) && s[zeros] == '1' {
		zeros++
	}
	return append(make([]byte, zeros), n.Bytes()...), nil
}

// ParseMultikey reads the publicKeyMultibase of a Multikey (FEP-521a): an Ed25519 key (multicodec 0xed, the
// varint 0xed 0x01) or an ML-DSA-44 key (multicodec 0x1210, the varint 0x90 0x24).
func ParseMultikey(s string) (crypto.PublicKey, error) {
	b, err := decodeMultibase(s)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKey, err)
	}
	switch {
	case len(b) == 2+ed25519.PublicKeySize && b[0] == 0xed && b[1] == 0x01:
		return ed25519.PublicKey(b[2:]), nil
	case len(b) == 2+mldsa.MLDSA44().PublicKeySize() && b[0] == 0x90 && b[1] == 0x24:
		k, err := mldsa.NewPublicKey(mldsa.MLDSA44(), b[2:])
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrKey, err)
		}
		return k, nil
	}
	return nil, fmt.Errorf("%w: neither an Ed25519 nor an ML-DSA-44 Multikey", ErrKey)
}
