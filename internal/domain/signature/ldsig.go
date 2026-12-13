// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/piprate/json-gold/ld"
)

// The linked data signatures of Mastodon and Misskey: RsaSignature2017 over the URDNA2015 canonical form
// (ADR-0005 §4).
//
// The contexts are embedded and nothing else is loaded: a document cannot make the relay fetch anything. They are
// the ActivityStreams vocabulary, security/v1, identity/v1 (whose original host no longer answers) and the
// WebFinger context of Mastodon 4.5 and later, under both schemes.

//go:embed contexts/*.json
var contextFiles embed.FS

var contexts = map[string]string{
	"https://www.w3.org/ns/activitystreams":        "activitystreams",
	"http://www.w3.org/ns/activitystreams":         "activitystreams",
	"https://w3id.org/security/v1":                 "security-v1",
	"http://w3id.org/security/v1":                  "security-v1",
	"https://w3id.org/identity/v1":                 "identity-v1",
	"http://w3id.org/identity/v1":                  "identity-v1",
	"https://purl.archive.org/socialweb/webfinger": "webfinger",
	"http://purl.archive.org/socialweb/webfinger":  "webfinger",
}

// errUnknownContext marks a document that uses a context that is not embedded.
var errUnknownContext = errors.New("unknown JSON-LD context")

type embeddedLoader struct{}

func (embeddedLoader) LoadDocument(u string) (*ld.RemoteDocument, error) {
	name, ok := contexts[u]
	if !ok {
		return nil, fmt.Errorf("%w: %s", errUnknownContext, u)
	}
	raw, err := contextFiles.ReadFile("contexts/" + name + ".json")
	if err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return &ld.RemoteDocument{DocumentURL: u, Document: doc}, nil
}

// Limits bound the work that one document may cause (ADR-0005 §4). Beyond them, the verdict is Unverifiable.
type Limits struct {
	Bytes      int // of the document
	Quads      int // of its RDF form
	BlankNodes int // URDNA2015 grows fast with blank nodes of the same shape
}

// DefaultLimits are far above what posts and profiles need, and far below what makes canonicalization slow.
var DefaultLimits = Limits{Bytes: 512 << 10, Quads: 20000, BlankNodes: 128}

// LDSignature is the linked data signature of a document.
type LDSignature struct {
	Type    string `json:"type"`
	Creator string `json:"creator"` // the key's ID
	Created string `json:"created"`
	Expires string `json:"expires,omitempty"`
	Value   string `json:"signatureValue"`
}

// LDSignatureOf returns the linked data signature of a document, or nil when it has none.
func LDSignatureOf(doc []byte) *LDSignature {
	var d struct {
		Signature *LDSignature `json:"signature"`
	}
	if json.Unmarshal(doc, &d) != nil || d.Signature == nil || d.Signature.Creator == "" {
		return nil
	}
	return d.Signature
}

// VerifyLD checks the linked data signature of a document with the key of its creator. The caller checks that the
// key belongs to the author.
func VerifyLD(doc []byte, key crypto.PublicKey, now time.Time, l Limits) (Verdict, error) {
	if len(doc) > l.Bytes {
		return Unverifiable, fmt.Errorf("a document of %d bytes", len(doc))
	}
	var d map[string]any
	if err := json.Unmarshal(doc, &d); err != nil {
		return Invalid, err
	}
	options, ok := d["signature"].(map[string]any)
	if !ok {
		return Absent, nil
	}
	if options["type"] != "RsaSignature2017" {
		return Unverifiable, fmt.Errorf("a signature of type %v", options["type"])
	}
	pub, ok := key.(*rsa.PublicKey)
	if !ok {
		return Invalid, fmt.Errorf("RsaSignature2017 with a %T", key)
	}
	value, _ := options["signatureValue"].(string)
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return Invalid, errors.New("the signature value is not base64")
	}
	if e, ok := options["expires"].(string); ok {
		if t, err := time.Parse(time.RFC3339, e); err == nil && now.After(t) {
			return Invalid, errors.New("the signature expired")
		}
	}
	delete(d, "signature")
	for _, k := range []string{"type", "id", "signatureValue"} {
		delete(options, k)
	}
	options["@context"] = "https://w3id.org/identity/v1"
	optionsHash, err := canonicalHash(options, l)
	if err != nil {
		return verdictOf(err), fmt.Errorf("the signature's options: %w", err)
	}
	docHash, err := canonicalHash(d, l)
	if err != nil {
		return verdictOf(err), fmt.Errorf("the document: %w", err)
	}
	h := sha256.Sum256([]byte(optionsHash + docHash))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig) != nil {
		return Invalid, ErrMismatch
	}
	return Valid, nil
}

var errLimit = errors.New("beyond the limits")

func verdictOf(err error) Verdict {
	if errors.Is(err, errUnknownContext) || errors.Is(err, errLimit) {
		return Unverifiable
	}
	var le *ld.JsonLdError
	if errors.As(err, &le) && le.Code == ld.LoadingRemoteContextFailed || errors.As(err, &le) && le.Code == ld.LoadingDocumentFailed {
		return Unverifiable
	}
	if strings.Contains(err.Error(), errUnknownContext.Error()) {
		return Unverifiable
	}
	return Invalid
}

func canonicalHash(doc map[string]any, l Limits) (string, error) {
	opts := ld.NewJsonLdOptions("")
	opts.DocumentLoader = embeddedLoader{}
	opts.ProcessingMode = ld.JsonLd_1_1
	proc := ld.NewJsonLdProcessor()
	out, err := proc.ToRDF(doc, opts)
	if err != nil {
		return "", err
	}
	ds, ok := out.(*ld.RDFDataset)
	if !ok {
		return "", fmt.Errorf("the RDF form is a %T", out)
	}
	quads, blanks := 0, map[string]bool{}
	for _, g := range ds.Graphs {
		quads += len(g)
		if quads > l.Quads {
			return "", fmt.Errorf("%w: more than %d quads", errLimit, l.Quads)
		}
		for _, q := range g {
			for _, n := range []ld.Node{q.Subject, q.Object, q.Graph} {
				if b, ok := n.(ld.BlankNode); ok {
					blanks[b.Attribute] = true
				}
			}
		}
	}
	if len(blanks) > l.BlankNodes {
		return "", fmt.Errorf("%w: more than %d blank nodes", errLimit, l.BlankNodes)
	}
	opts.Format = "application/n-quads"
	opts.Algorithm = ld.AlgorithmURDNA2015
	n, err := ld.NewNormalisationAlgorithm(ld.AlgorithmURDNA2015).Main(ds, opts)
	if err != nil {
		return "", err
	}
	s, ok := n.(string)
	if !ok {
		return "", fmt.Errorf("the canonical form is a %T", n)
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:]), nil
}
