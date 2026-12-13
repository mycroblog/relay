// SPDX-License-Identifier: AGPL-3.0-only

// Package signature decides whether signatures hold: HTTP signatures in both draft-cavage and RFC 9421 form, and
// the authors' linked data signatures and FEP-8b32 proofs (ADR-0005). It has no input or output: the caller
// gives it the request, the keys and the time.
package signature

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Scheme is a form of HTTP signature.
type Scheme string

// The schemes.
const (
	Cavage  Scheme = "draft-cavage"
	RFC9421 Scheme = "rfc9421"
)

// Other is the other scheme, to try after a refusal (ADR-0005 §3).
func (s Scheme) Other() Scheme {
	if s == Cavage {
		return RFC9421
	}
	return Cavage
}

// The errors of verification. Each is final for the request: the sender must sign it again. ErrMismatch alone may
// mean that the key changed, so it is worth fetching the key again once (ADR-0005 §2).
var (
	ErrUnsigned  = errors.New("the request has no signature")
	ErrMalformed = errors.New("the signature cannot be read")
	ErrCoverage  = errors.New("the signature does not cover what it must")
	ErrTime      = errors.New("the signature is out of its time")
	ErrDigest    = errors.New("the body does not match its digest")
	ErrAlgorithm = errors.New("the algorithm does not fit the key")
	ErrMismatch  = errors.New("the signature does not verify")
)

// Window is how far the time of a signature may be from now: Before in the past, After in the future. Mastodon
// accepts the same (ADR-0005 §1).
type Window struct{ Before, After time.Duration }

// DefaultWindow is the window of ADR-0005 §1.
var DefaultWindow = Window{Before: 12 * time.Hour, After: time.Hour}

// Request is what verification reads of a request that arrived.
type Request struct {
	Method string
	// Target is the request-target as it arrived: the path and the query.
	Target string
	// Host is the relay's configured host, not the Host header: a proxy may change that (ADR-0005 §1).
	Host   string
	Header http.Header
	// Body is the body; nil for a request without one.
	Body []byte
}

// Signature is a signature read from a request, not yet verified.
type Signature struct {
	Scheme    Scheme
	KeyID     string
	Algorithm string // as the request named it; empty when it named none
	Created   time.Time
	Covered   []string

	base string
	sig  []byte
}

// maxSignatureHeader bounds the signature headers, which are read before the key is known.
const maxSignatureHeader = 8 << 10

// Parse reads the signature of r and checks everything but the key: that it covers the method and target, the
// host, the digest of a body and a time, that the time is in the window, and that the body matches its digest.
func Parse(r Request, now time.Time, w Window) (*Signature, error) {
	if len(r.Header.Get("Signature")) > maxSignatureHeader || len(r.Header.Get("Signature-Input")) > maxSignatureHeader {
		return nil, fmt.Errorf("%w: a header too long", ErrMalformed)
	}
	var s *Signature
	var err error
	switch {
	case r.Header.Get("Signature-Input") != "":
		s, err = parseRFC9421(r)
	case r.Header.Get("Signature") != "":
		s, err = parseCavage(r)
	default:
		return nil, ErrUnsigned
	}
	if err != nil {
		return nil, err
	}
	if s.Created.IsZero() {
		return nil, fmt.Errorf("%w: no time", ErrCoverage)
	}
	if s.Created.Before(now.Add(-w.Before)) || s.Created.After(now.Add(w.After)) {
		return nil, fmt.Errorf("%w: signed at %s", ErrTime, s.Created.UTC().Format(time.RFC3339))
	}
	if r.Body != nil {
		if err := checkDigest(r); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func parseCavage(r Request) (*Signature, error) {
	params := map[string]string{}
	for part := range strings.SplitSeq(r.Header.Get("Signature"), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return nil, fmt.Errorf("%w: a parameter without a value", ErrMalformed)
		}
		if uq, err := strconv.Unquote(v); err == nil {
			v = uq
		}
		params[k] = v
	}
	s := &Signature{Scheme: Cavage, KeyID: params["keyId"], Algorithm: strings.ToLower(params["algorithm"])}
	if s.KeyID == "" || params["signature"] == "" {
		return nil, fmt.Errorf("%w: no keyId or signature", ErrMalformed)
	}
	sig, err := base64.StdEncoding.DecodeString(params["signature"])
	if err != nil {
		return nil, fmt.Errorf("%w: the signature is not base64", ErrMalformed)
	}
	s.sig = sig
	headers := params["headers"]
	if headers == "" {
		headers = "date" // the draft's default
	}
	s.Covered = strings.Fields(strings.ToLower(headers))
	lines := make([]string, 0, len(s.Covered))
	for _, h := range s.Covered {
		var v string
		switch h {
		case "(request-target)":
			v = strings.ToLower(r.Method) + " " + r.Target
		case "(created)", "(expires)":
			v = params[strings.Trim(h, "()")]
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				return nil, fmt.Errorf("%w: %s is not a number", ErrMalformed, h)
			}
		case "host":
			v = r.Host
		default:
			vs := r.Header.Values(h)
			if len(vs) == 0 {
				return nil, fmt.Errorf("%w: %s is covered but missing", ErrMalformed, h)
			}
			v = strings.Join(trimAll(vs), ", ")
		}
		lines = append(lines, h+": "+v)
	}
	s.base = strings.Join(lines, "\n")
	if !slices.Contains(s.Covered, "(request-target)") || !slices.Contains(s.Covered, "host") {
		return nil, fmt.Errorf("%w: (request-target) and host", ErrCoverage)
	}
	if r.Body != nil && !slices.Contains(s.Covered, "digest") {
		return nil, fmt.Errorf("%w: digest", ErrCoverage)
	}
	switch {
	case slices.Contains(s.Covered, "(created)"):
		n, _ := strconv.ParseInt(params["created"], 10, 64)
		s.Created = time.Unix(n, 0)
	case slices.Contains(s.Covered, "date"):
		t, err := http.ParseTime(r.Header.Get("Date"))
		if err != nil {
			return nil, fmt.Errorf("%w: Date", ErrMalformed)
		}
		s.Created = t
	}
	return s, nil
}

func trimAll(vs []string) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = strings.TrimSpace(v)
	}
	return out
}

func parseRFC9421(r Request) (*Signature, error) {
	inputs, err := parseDictionary(strings.Join(r.Header.Values("Signature-Input"), ", "))
	if err != nil {
		return nil, fmt.Errorf("%w: Signature-Input: %w", ErrMalformed, err)
	}
	sigs, err := parseDictionary(strings.Join(r.Header.Values("Signature"), ", "))
	if err != nil {
		return nil, fmt.Errorf("%w: Signature: %w", ErrMalformed, err)
	}
	// The first signature with a key ID is the sender's; others may be proxies'.
	for _, in := range inputs {
		keyid, ok := in.param("keyid")
		if !in.inner || !ok || keyid.kind != 's' {
			continue
		}
		var sig []byte
		for _, m := range sigs {
			if m.key == in.key && !m.inner && m.item.kind == 'b' {
				sig = m.item.bytes
			}
		}
		if sig == nil {
			return nil, fmt.Errorf("%w: no signature labelled %s", ErrMalformed, in.key)
		}
		s := &Signature{Scheme: RFC9421, KeyID: keyid.str, sig: sig}
		if alg, ok := in.param("alg"); ok {
			s.Algorithm = alg.str
		}
		if c, ok := in.param("created"); ok && c.kind == 'i' {
			s.Created = time.Unix(c.num, 0)
		}
		if e, ok := in.param("expires"); ok && e.kind == 'i' {
			if !time.Unix(e.num, 0).After(s.Created) {
				return nil, fmt.Errorf("%w: expires before it was created", ErrMalformed)
			}
		}
		lines := make([]string, 0, len(in.list)+1)
		for _, it := range in.list {
			if it.kind != 's' {
				return nil, fmt.Errorf("%w: a component that is not a string", ErrMalformed)
			}
			name := it.str
			s.Covered = append(s.Covered, name)
			v, err := component(r, name)
			if err != nil {
				return nil, err
			}
			lines = append(lines, strconv.Quote(name)+": "+v)
		}
		s.base = strings.Join(append(lines, `"@signature-params": `+in.raw), "\n")
		target := slices.Contains(s.Covered, "@target-uri") ||
			slices.Contains(s.Covered, "@path") && slices.Contains(s.Covered, "@authority") ||
			slices.Contains(s.Covered, "@request-target") && slices.Contains(s.Covered, "@authority")
		if !slices.Contains(s.Covered, "@method") || !target {
			return nil, fmt.Errorf("%w: @method and @target-uri", ErrCoverage)
		}
		if r.Body != nil && !slices.Contains(s.Covered, "content-digest") {
			return nil, fmt.Errorf("%w: content-digest", ErrCoverage)
		}
		return s, nil
	}
	return nil, fmt.Errorf("%w: no signature with a keyid", ErrMalformed)
}

// component is the value of a covered component (RFC 9421 §2).
func component(r Request, name string) (string, error) {
	u, err := url.ParseRequestURI(r.Target)
	if err != nil {
		return "", fmt.Errorf("%w: the request target", ErrMalformed)
	}
	switch name {
	case "@method":
		return r.Method, nil
	case "@target-uri":
		return "https://" + r.Host + r.Target, nil
	case "@authority":
		return r.Host, nil
	case "@scheme":
		return "https", nil
	case "@request-target":
		return r.Target, nil
	case "@path":
		return u.EscapedPath(), nil
	case "@query":
		return "?" + u.RawQuery, nil
	}
	if strings.HasPrefix(name, "@") || strings.ToLower(name) != name {
		return "", fmt.Errorf("%w: the component %s is not supported", ErrMalformed, name)
	}
	vs := r.Header.Values(name)
	if len(vs) == 0 {
		return "", fmt.Errorf("%w: %s is covered but missing", ErrMalformed, name)
	}
	return strings.Join(trimAll(vs), ", "), nil
}

// checkDigest checks Content-Digest or Digest against the body. When both are present, both must match.
func checkDigest(r Request) error {
	checked := false
	if cd := r.Header.Get("Content-Digest"); cd != "" {
		members, err := parseDictionary(cd)
		if err != nil {
			return fmt.Errorf("%w: Content-Digest: %w", ErrMalformed, err)
		}
		for _, m := range members {
			want, ok := digestOf(m.key, r.Body)
			if !ok || m.inner || m.item.kind != 'b' {
				continue
			}
			if !equal(m.item.bytes, want) {
				return ErrDigest
			}
			checked = true
		}
	}
	if d := r.Header.Get("Digest"); d != "" {
		for part := range strings.SplitSeq(d, ",") {
			alg, val, ok := strings.Cut(strings.TrimSpace(part), "=")
			want, known := digestOf(strings.ToLower(alg), r.Body)
			if !ok || !known {
				continue
			}
			got, err := base64.StdEncoding.DecodeString(val)
			if err != nil || !equal(got, want) {
				return ErrDigest
			}
			checked = true
		}
	}
	if !checked {
		return fmt.Errorf("%w: no SHA-256 or SHA-512 digest", ErrDigest)
	}
	return nil
}

func digestOf(alg string, body []byte) ([]byte, bool) {
	switch alg {
	case "sha-256":
		s := sha256.Sum256(body)
		return s[:], true
	case "sha-512":
		s := sha512.Sum512(body)
		return s[:], true
	}
	return nil, false
}

func equal(a, b []byte) bool { return len(a) == len(b) && string(a) == string(b) }

// Verify checks the signature with the signer's public key.
func (s *Signature) Verify(key crypto.PublicKey) error {
	return verify(key, s.Algorithm, []byte(s.base), s.sig)
}

func verify(key crypto.PublicKey, alg string, msg, sig []byte) error {
	switch k := key.(type) {
	case *rsa.PublicKey:
		switch alg {
		case "", "hs2019", "rsa-sha256", "rsa-v1_5-sha256":
			h := sha256.Sum256(msg)
			if rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], sig) != nil {
				return ErrMismatch
			}
			return nil
		case "rsa-pss-sha512":
			h := sha512.Sum512(msg)
			if rsa.VerifyPSS(k, crypto.SHA512, h[:], sig, &rsa.PSSOptions{SaltLength: 64}) != nil {
				return ErrMismatch
			}
			return nil
		}
	case ed25519.PublicKey:
		if alg == "" || alg == "hs2019" || alg == "ed25519" {
			if !ed25519.Verify(k, msg, sig) {
				return ErrMismatch
			}
			return nil
		}
	case *ecdsa.PublicKey:
		if alg == "" || alg == "hs2019" || alg == "ecdsa-p256-sha256" {
			h := sha256.Sum256(msg)
			if len(sig) == 64 { // RFC 9421 §3.3.4: r and s, 32 bytes each
				if !ecdsa.Verify(k, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
					return ErrMismatch
				}
				return nil
			}
			if !ecdsa.VerifyASN1(k, h[:], sig) {
				return ErrMismatch
			}
			return nil
		}
	default:
		return fmt.Errorf("%w: a %T", ErrKey, key)
	}
	return fmt.Errorf("%w: %q with a %T", ErrAlgorithm, alg, key)
}
