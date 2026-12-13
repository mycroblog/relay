// SPDX-License-Identifier: AGPL-3.0-only

package signature

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Outgoing is a request that the relay signs.
type Outgoing struct {
	Method string
	URL    *url.URL
	// Body is the body; nil for a request without one.
	Body []byte
	Now  time.Time
}

// Signer is the relay's key with the ID it is published under.
type Signer struct {
	KeyID string
	Key   *rsa.PrivateKey
}

// Sign returns the headers that sign o in the scheme: Date and Digest or Content-Digest, and the signature.
// Both schemes cover the method, the target, the host and the digest of a body (ADR-0005 §3).
func Sign(o Outgoing, s Signer, scheme Scheme) (http.Header, error) {
	if s.Key == nil || s.KeyID == "" {
		return nil, errors.New("signature: no key")
	}
	if o.URL == nil || o.URL.Host == "" {
		return nil, errors.New("signature: no URL")
	}
	h := http.Header{}
	h.Set("Date", o.Now.UTC().Format(http.TimeFormat))
	var sum [32]byte
	if o.Body != nil {
		sum = sha256.Sum256(o.Body)
	}
	digest := base64.StdEncoding.EncodeToString(sum[:])
	target := o.URL.RequestURI()

	var base string
	if scheme == RFC9421 {
		components := `"@method" "@target-uri"`
		lines := []string{`"@method": ` + o.Method, `"@target-uri": ` + "https://" + o.URL.Host + target}
		if o.Body != nil {
			cd := "sha-256=:" + digest + ":"
			h.Set("Content-Digest", cd)
			components += ` "content-digest"`
			lines = append(lines, `"content-digest": `+cd)
		}
		params := "(" + components + ");created=" + strconv.FormatInt(o.Now.Unix(), 10) +
			";keyid=" + strconv.Quote(s.KeyID) + `;alg="rsa-v1_5-sha256"`
		base = strings.Join(append(lines, `"@signature-params": `+params), "\n")
		sig, err := signRSA(s.Key, base)
		if err != nil {
			return nil, err
		}
		h.Set("Signature-Input", "sig1="+params)
		h.Set("Signature", "sig1=:"+sig+":")
		return h, nil
	}

	names := []string{"(request-target)", "host", "date"}
	lines := []string{"(request-target): " + strings.ToLower(o.Method) + " " + target, "host: " + o.URL.Host, "date: " + h.Get("Date")}
	if o.Body != nil {
		h.Set("Digest", "SHA-256="+digest)
		names = append(names, "digest")
		lines = append(lines, "digest: SHA-256="+digest)
	}
	base = strings.Join(lines, "\n")
	sig, err := signRSA(s.Key, base)
	if err != nil {
		return nil, err
	}
	h.Set("Signature", `keyId=`+strconv.Quote(s.KeyID)+`,algorithm="rsa-sha256",headers="`+strings.Join(names, " ")+`",signature="`+sig+`"`)
	return h, nil
}

func signRSA(k *rsa.PrivateKey, msg string) (string, error) {
	h := sha256.Sum256([]byte(msg))
	// PKCS #1 v1.5 is deterministic: it needs no randomness.
	sig, err := rsa.SignPKCS1v15(nil, k, crypto.SHA256, h[:])
	return base64.StdEncoding.EncodeToString(sig), err
}
