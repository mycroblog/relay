// SPDX-License-Identifier: AGPL-3.0-only

package signature_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// The key and documents of the test vectors of FEP-8b32 (fep-8b32.feature) and of the W3C Data Integrity EdDSA
// Cryptosuites (§B.2, the eddsa-jcs-2022 representation).
const vectorKey = "z6MkrJVnaZkeFzdQyMZu1cgjg7k1pZZ6pvBQ7XJPt4swbTQ2"

const fepNote = `{
  "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/data-integrity/v2"],
  "id": "https://server.example/activities/1",
  "type": "Create",
  "actor": "https://server.example/users/alice",
  "object": {
    "id": "https://server.example/objects/1",
    "type": "Note",
    "attributedTo": "https://server.example/users/alice",
    "content": "Hello world",
    "location": {"type": "Place", "longitude": -71.184902, "latitude": 25.273962}
  },
  "proof": {
    "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/data-integrity/v2"],
    "type": "DataIntegrityProof",
    "cryptosuite": "eddsa-jcs-2022",
    "verificationMethod": "https://server.example/users/alice#ed25519-key",
    "proofPurpose": "assertionMethod",
    "proofValue": "z42ffGu6AUKPCFcFPiabmUvnGLPJzC7e4DGWC52NUasSSH37UMa9c58tdgVszUcZfytxa4fQ5TYHaJENCxUDe9SdL",
    "created": "2023-02-24T23:36:38Z"
  }
}`

func fepExpiring(expires, value string) string {
	return `{
  "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/data-integrity/v2"],
  "id": "https://server.example/activities/1",
  "type": "Create",
  "actor": "https://server.example/users/alice",
  "object": {
    "id": "https://server.example/objects/1",
    "type": "Note",
    "attributedTo": "https://server.example/users/alice",
    "content": "Hello world"
  },
  "proof": {
    "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/data-integrity/v2"],
    "type": "DataIntegrityProof",
    "cryptosuite": "eddsa-jcs-2022",
    "verificationMethod": "https://server.example/users/alice#ed25519-key",
    "proofPurpose": "assertionMethod",
    "proofValue": "` + value + `",
    "created": "2023-02-24T23:36:38Z",
    "expires": "` + expires + `"
  }
}`
}

const w3cCredential = `{
  "@context": ["https://www.w3.org/ns/credentials/v2", "https://www.w3.org/ns/credentials/examples/v2"],
  "id": "urn:uuid:58172aac-d8ba-11ed-83dd-0b3aef56cc33",
  "type": ["VerifiableCredential", "AlumniCredential"],
  "name": "Alumni Credential",
  "description": "A minimum viable example of an Alumni Credential.",
  "issuer": "https://vc.example/issuers/5678",
  "validFrom": "2023-01-01T00:00:00Z",
  "credentialSubject": {"id": "did:example:abcdefgh", "alumniOf": "The School of Examples"},
  "proof": {
    "type": "DataIntegrityProof",
    "cryptosuite": "eddsa-jcs-2022",
    "created": "2023-02-24T23:36:38Z",
    "verificationMethod": "did:key:z6MkrJVnaZkeFzdQyMZu1cgjg7k1pZZ6pvBQ7XJPt4swbTQ2#z6MkrJVnaZkeFzdQyMZu1cgjg7k1pZZ6pvBQ7XJPt4swbTQ2",
    "proofPurpose": "assertionMethod",
    "@context": ["https://www.w3.org/ns/credentials/v2", "https://www.w3.org/ns/credentials/examples/v2"],
    "proofValue": "z2HnFSSPPBzR36zdDgK8PbEHeXbR56YF24jwMpt3R1eHXQzJDMWS93FCzpvJpwTWd3GAVFuUfjoJdcnTMuVor51aX"
  }
}`

func TestVerifyProofVectors(t *testing.T) {
	key, err := signature.ParseMultikey(vectorKey)
	if err != nil {
		t.Fatal(err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	const limit = 64 << 10
	for name, c := range map[string]struct {
		doc  string
		want signature.Verdict
	}{
		"FEP-8b32 note":       {fepNote, signature.Valid},
		"FEP-8b32 future":     {fepExpiring("3000-01-01T00:00:00Z", "z4bp44KNvTEeb7h8gY7tpbF9EaJxzbcYc6JNPxMv1wdWDakBt2vVEC3UzjctghA5XP2NevDnDCPzph2oNNb3qRJ8K"), signature.Valid},
		"FEP-8b32 expired":    {fepExpiring("2023-02-24T23:36:39Z", "z25og1nNL6TLjQ8fHK4WmzWZzjb8BhcVvaoXToxE9qpcB6iqCWmWhmSAifmcWA11rtdomgGpkRNeEPDMXWJY5BDVQ"), signature.Invalid},
		"W3C credential":      {w3cCredential, signature.Valid},
		"changed content":     {strings.Replace(fepNote, "Hello world", "Hello World", 1), signature.Invalid},
		"changed number":      {strings.Replace(fepNote, "25.273962", "25.273963", 1), signature.Invalid},
		"another cryptosuite": {strings.Replace(fepNote, "eddsa-jcs-2022", "eddsa-rdfc-2022", 1), signature.Unverifiable},
		"another purpose":     {strings.Replace(fepNote, `"assertionMethod"`, `"authentication"`, 1), signature.Invalid},
		"unproven":            {`{"type":"Create"}`, signature.Absent},
		"a context not leading": {strings.Replace(fepNote, `"@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/data-integrity/v2"],
  "id"`, `"@context": ["https://www.w3.org/ns/activitystreams"],
  "id"`, 1), signature.Invalid},
	} {
		if got, err := signature.VerifyProof([]byte(c.doc), key, now, limit); got != c.want {
			t.Errorf("%s: %s (%v), want %s", name, got, err, c.want)
		}
	}
	if got, _ := signature.VerifyProof([]byte(fepNote), other, now, limit); got != signature.Invalid {
		t.Errorf("another key: %s", got)
	}
	if got, _ := signature.VerifyProof([]byte(fepNote), key, now, 100); got != signature.Unverifiable {
		t.Errorf("beyond the limit: %s", got)
	}
	p := signature.ProofOf([]byte(fepNote))
	if p == nil || p.VerificationMethod != "https://server.example/users/alice#ed25519-key" || p.Cryptosuite != "eddsa-jcs-2022" {
		t.Errorf("ProofOf: %+v", p)
	}
}

func TestParseMultikey(t *testing.T) {
	for _, bad := range []string{"", "z", "u6MkrJVnaZkeFzdQyMZu1cgjg7k1pZZ6pvBQ7XJPt4swbTQ2", "z6MkrJVnaZkeFzdQyMZu1cgjg7k1pZZ6pvBQ7XJPt4swbTQ0", "zDnaegE6RR3atJtHKwTRTWHsJ3kNHqFwv7n9YjTgmU7TyfU76"} {
		if _, err := signature.ParseMultikey(bad); err == nil {
			t.Errorf("%q parses", bad)
		}
	}
}

func TestVerifyProofMLDSA44(t *testing.T) {
	raw, err := os.ReadFile("testdata/vectors/mldsa44-jcs-2024.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Key      string          `json:"publicKeyMultibase"`
		Document json.RawMessage `json:"document"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	key, err := signature.ParseMultikey(v.Key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	if got, err := signature.VerifyProof(v.Document, key, now, 64<<10); got != signature.Valid {
		t.Fatalf("%s: %v", got, err)
	}
	changed := bytes.Replace(v.Document, []byte("JOHN"), []byte("JANE"), 1)
	if got, _ := signature.VerifyProof(changed, key, now, 64<<10); got != signature.Invalid {
		t.Errorf("changed: %s", got)
	}
	ed, _ := signature.ParseMultikey(vectorKey)
	if got, _ := signature.VerifyProof(v.Document, ed, now, 64<<10); got != signature.Invalid {
		t.Errorf("an Ed25519 key: %s", got)
	}
	other, _ := mldsa.GenerateKey(mldsa.MLDSA44())
	if got, _ := signature.VerifyProof(v.Document, other.PublicKey(), now, 64<<10); got != signature.Invalid {
		t.Errorf("another key: %s", got)
	}
}
