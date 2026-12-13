package probe

import (
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/piprate/json-gold/ld"
)

// The contexts are embedded: nothing a server sends makes the relay fetch one. identity-v1.json holds only the
// terms that signature options use; w3id.org redirects the original to a host that no longer answers.
// webfinger.json is Mastodon's, which its actors use since 4.5.
//
//go:embed contexts/*.json
var contextFiles embed.FS

var contexts = map[string]string{
	"https://www.w3.org/ns/activitystreams":        "activitystreams",
	"https://w3id.org/security/v1":                 "security-v1",
	"https://w3id.org/identity/v1":                 "identity-v1",
	"https://purl.archive.org/socialweb/webfinger": "webfinger",
	"http://purl.archive.org/socialweb/webfinger":  "webfinger",
}

type loader struct{}

func (loader) LoadDocument(u string) (*ld.RemoteDocument, error) {
	name, ok := contexts[u]
	if !ok {
		return nil, ld.NewJsonLdError(ld.LoadingDocumentFailed, "the context "+u+" is not embedded")
	}
	b, err := contextFiles.ReadFile("contexts/" + name + ".json")
	if err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	return &ld.RemoteDocument{DocumentURL: u, Document: doc}, nil
}

// LDSignature is the RsaSignature2017 of an activity.
type LDSignature struct {
	Type    string `json:"type"`
	Creator string `json:"creator"`
	Created string `json:"created"`
	Expires string `json:"expires"`
	Value   string `json:"signatureValue"`
}

// ParseLDSignature returns the linked data signature of body, or nil when it has none.
func ParseLDSignature(body []byte) *LDSignature {
	var a struct {
		Signature *LDSignature `json:"signature"`
	}
	if json.Unmarshal(body, &a) != nil {
		return nil
	}
	return a.Signature
}

// VerifyLDSignature checks the linked data signature of body with its creator's public key.
func VerifyLDSignature(body []byte, publicPEM string) error {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return err
	}
	options, ok := doc["signature"].(map[string]any)
	if !ok {
		return errors.New("no signature")
	}
	if options["type"] != "RsaSignature2017" {
		return fmt.Errorf("signature type %v", options["type"])
	}
	value, _ := options["signatureValue"].(string)
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return err
	}
	delete(doc, "signature")
	for _, k := range []string{"type", "id", "signatureValue"} {
		delete(options, k)
	}
	options["@context"] = "https://w3id.org/identity/v1"
	optionsHash, err := canonicalHash(options)
	if err != nil {
		return fmt.Errorf("the options: %w", err)
	}
	docHash, err := canonicalHash(doc)
	if err != nil {
		return fmt.Errorf("the document: %w", err)
	}
	return verifyRSA(publicPEM, optionsHash+docHash, sig)
}

func canonicalHash(doc map[string]any) (string, error) {
	o := ld.NewJsonLdOptions("")
	o.DocumentLoader = loader{}
	o.Algorithm = ld.AlgorithmURDNA2015
	o.Format = "application/n-quads"
	out, err := ld.NewJsonLdProcessor().Normalize(doc, o)
	if err != nil {
		return "", err
	}
	s, ok := out.(string)
	if !ok {
		return "", fmt.Errorf("the canonical form is a %T", out)
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:]), nil
}
