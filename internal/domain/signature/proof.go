// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"bytes"
	"crypto"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

// The FEP-8b32 object integrity proofs: a DataIntegrityProof with the cryptosuite eddsa-jcs-2022 or
// mldsa44-jcs-2024 (ADR-0005 §4). Neither needs JSON-LD processing: the document is canonicalized with JCS.

// Proof is the proof of a document.
type Proof struct {
	Type               string `json:"type"`
	Cryptosuite        string `json:"cryptosuite"`
	VerificationMethod string `json:"verificationMethod"` // the key's ID
	ProofPurpose       string `json:"proofPurpose"`
	Created            string `json:"created"`
	Expires            string `json:"expires,omitempty"`
	Value              string `json:"proofValue"`
}

// ProofOf returns the proof of a document, or nil when it has none. A document with several proofs is read for
// the first.
func ProofOf(doc []byte) *Proof {
	var d struct {
		Proof json.RawMessage `json:"proof"`
	}
	if json.Unmarshal(doc, &d) != nil || len(d.Proof) == 0 {
		return nil
	}
	var p Proof
	if json.Unmarshal(d.Proof, &p) != nil {
		var ps []Proof
		if json.Unmarshal(d.Proof, &ps) != nil || len(ps) == 0 {
			return nil
		}
		p = ps[0]
	}
	if p.VerificationMethod == "" {
		return nil
	}
	return &p
}

// VerifyProof checks the proof of a document with the key of its verification method, following the algorithms of
// the W3C Data Integrity EdDSA Cryptosuites (§3.3.2, eddsa-jcs-2022) and Quantum-Resistant Cryptosuites
// (mldsa44-jcs-2024). The caller checks that the key belongs to the author.
func VerifyProof(doc []byte, key crypto.PublicKey, now time.Time, maxBytes int) (Verdict, error) {
	if len(doc) > maxBytes {
		return Unverifiable, fmt.Errorf("a document of %d bytes", len(doc))
	}
	if !validUTF8(doc) {
		return Invalid, errors.New("not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var d map[string]any
	if err := dec.Decode(&d); err != nil {
		return Invalid, err
	}
	options, ok := d["proof"].(map[string]any)
	if !ok {
		if _, many := d["proof"].([]any); many {
			return Unverifiable, errors.New("a set of proofs")
		}
		return Absent, nil
	}
	suite := options["cryptosuite"]
	if options["type"] != "DataIntegrityProof" || suite != "eddsa-jcs-2022" && suite != "mldsa44-jcs-2024" {
		return Unverifiable, fmt.Errorf("a proof of type %v and cryptosuite %v", options["type"], suite)
	}
	if options["proofPurpose"] != "assertionMethod" {
		return Invalid, fmt.Errorf("a proof for %v", options["proofPurpose"])
	}
	if e, ok := options["expires"].(string); ok {
		t, err := time.Parse(time.RFC3339, e)
		if err != nil || now.After(t) {
			return Invalid, errors.New("the proof expired")
		}
	}
	value, _ := options["proofValue"].(string)
	sig, err := decodeMultibase(value)
	if err != nil {
		return Invalid, fmt.Errorf("the proof value: %w", err)
	}
	delete(d, "proof")
	delete(options, "proofValue")
	if suite == "mldsa44-jcs-2024" {
		// The proof configuration takes the document's context (Quantum-Resistant Cryptosuites §3.2.4).
		if dc, ok := d["@context"]; ok {
			options["@context"] = dc
		}
	} else if pc, ok := options["@context"]; ok {
		// The document's context must start with the proof's (§3.3.2 step 4.1), and is replaced by it.
		pcs, ok1 := pc.([]any)
		dcs, ok2 := d["@context"].([]any)
		if !ok1 || !ok2 || len(dcs) < len(pcs) || !reflect.DeepEqual(dcs[:len(pcs)], pcs) {
			return Invalid, errors.New("the document's context does not start with the proof's")
		}
		d["@context"] = pc
	}
	config, err := canonicalValue(options)
	if err != nil {
		return Invalid, err
	}
	data, err := canonicalValue(d)
	if err != nil {
		return Invalid, err
	}
	ch, dh := sha256.Sum256(config), sha256.Sum256(data)
	msg := append(ch[:], dh[:]...)
	switch k := key.(type) {
	case ed25519.PublicKey:
		if suite != "eddsa-jcs-2022" {
			return Invalid, fmt.Errorf("%v with an Ed25519 key", suite)
		}
		if len(sig) != ed25519.SignatureSize || !ed25519.Verify(k, msg, sig) {
			return Invalid, ErrMismatch
		}
	case *mldsa.PublicKey:
		if suite != "mldsa44-jcs-2024" || k.Parameters() != mldsa.MLDSA44() {
			return Invalid, fmt.Errorf("%v with an ML-DSA key", suite)
		}
		if mldsa.Verify(k, msg, sig, nil) != nil {
			return Invalid, ErrMismatch
		}
	default:
		return Invalid, fmt.Errorf("%v with a %T", suite, key)
	}
	return Valid, nil
}
