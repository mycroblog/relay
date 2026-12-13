package probe

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Scheme is a way to sign an HTTP request.
type Scheme string

// The two schemes that ActivityPub servers use.
const (
	Cavage  Scheme = "draft-cavage"
	RFC9421 Scheme = "rfc9421"
)

// Key is an RSA key of the relay's actor with the ID it is published under.
type Key struct {
	ID      string
	Private *rsa.PrivateKey
}

// NewKey makes a key.
func NewKey(id string) (Key, error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	return Key{ID: id, Private: k}, err
}

// PublicPEM is the key as an actor document carries it.
func (k Key) PublicPEM() string {
	der, err := x509.MarshalPKIXPublicKey(&k.Private.PublicKey)
	if err != nil {
		panic(err) // an RSA key always marshals
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func (k Key) sign(message string) (string, error) {
	sum := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.Private, crypto.SHA256, sum[:])
	return base64.StdEncoding.EncodeToString(sig), err
}

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// Sign signs req, whose body is body (nil for a GET).
func Sign(req *http.Request, body []byte, k Key, scheme Scheme) error {
	if scheme == RFC9421 {
		return signRFC9421(req, body, k)
	}
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	names := []string{"(request-target)", "host", "date"}
	if body != nil {
		req.Header.Set("Digest", "SHA-256="+digest(body))
		names = append(names, "digest")
	}
	base, err := cavageBase(req, req.URL.Host, names, nil)
	if err != nil {
		return err
	}
	sig, err := k.sign(base)
	if err != nil {
		return err
	}
	req.Header.Set("Signature", fmt.Sprintf(`keyId="%s",algorithm="rsa-sha256",headers="%s",signature="%s"`, k.ID, strings.Join(names, " "), sig))
	return nil
}

func signRFC9421(req *http.Request, body []byte, k Key) error {
	components := `"@method" "@target-uri"`
	lines := []string{`"@method": ` + req.Method, `"@target-uri": ` + req.URL.String()}
	if body != nil {
		cd := "sha-256=:" + digest(body) + ":"
		req.Header.Set("Content-Digest", cd)
		components += ` "content-digest"`
		lines = append(lines, `"content-digest": `+cd)
	}
	params := fmt.Sprintf(`(%s);created=%d;keyid="%s";alg="rsa-v1_5-sha256"`, components, time.Now().Unix(), k.ID)
	lines = append(lines, `"@signature-params": `+params)
	sig, err := k.sign(strings.Join(lines, "\n"))
	if err != nil {
		return err
	}
	req.Header.Set("Signature-Input", "sig1="+params)
	req.Header.Set("Signature", "sig1=:"+sig+":")
	return nil
}

// Signature is the parsed HTTP signature of a request that arrived.
type Signature struct {
	Scheme  Scheme
	KeyID   string
	Covered []string

	base string
	sig  []byte
}

var (
	cavageParam = regexp.MustCompile(`(\w+)=(?:"([^"]*)"|(\d+))`)
	rfcInput    = regexp.MustCompile(`^(\w+)=(\(([^)]*)\)(.*))$`)
	rfcKeyID    = regexp.MustCompile(`;keyid="([^"]*)"`)
)

// ParseSignature reads the signature of a request to host and checks the digest of the body.
func ParseSignature(req *http.Request, host string, body []byte) (*Signature, error) {
	if in := req.Header.Get("Signature-Input"); in != "" {
		return parseRFC9421(req, host, in, body)
	}
	p := map[string]string{}
	for _, m := range cavageParam.FindAllStringSubmatch(req.Header.Get("Signature"), -1) {
		p[m[1]] = m[2] + m[3]
	}
	if p["keyId"] == "" || p["signature"] == "" {
		return nil, errors.New("no signature")
	}
	sig, err := base64.StdEncoding.DecodeString(p["signature"])
	if err != nil {
		return nil, fmt.Errorf("the signature is not base64: %w", err)
	}
	names := strings.Fields(strings.ToLower(p["headers"]))
	base, err := cavageBase(req, host, names, p)
	if err != nil {
		return nil, err
	}
	if body != nil {
		got := req.Header.Get("Digest")
		if name, value, _ := strings.Cut(got, "="); !strings.EqualFold(name, "sha-256") || value != digest(body) {
			return nil, fmt.Errorf("the Digest header %q does not match the body", got)
		}
	}
	return &Signature{Scheme: Cavage, KeyID: p["keyId"], Covered: names, base: base, sig: sig}, nil
}

func cavageBase(req *http.Request, host string, names []string, params map[string]string) (string, error) {
	lines := make([]string, 0, len(names))
	for _, n := range names {
		switch n {
		case "(request-target)":
			lines = append(lines, n+": "+strings.ToLower(req.Method)+" "+req.URL.RequestURI())
		case "(created)", "(expires)":
			lines = append(lines, n+": "+params[strings.Trim(n, "()")])
		case "host":
			lines = append(lines, "host: "+host)
		default:
			v := req.Header.Values(n)
			if len(v) == 0 {
				return "", fmt.Errorf("the signature covers %s, which is missing", n)
			}
			lines = append(lines, n+": "+strings.Join(v, ", "))
		}
	}
	return strings.Join(lines, "\n"), nil
}

func parseRFC9421(req *http.Request, host, in string, body []byte) (*Signature, error) {
	m := rfcInput.FindStringSubmatch(in)
	if m == nil {
		return nil, fmt.Errorf("unsupported Signature-Input %q", in)
	}
	encoded := strings.TrimPrefix(req.Header.Get("Signature"), m[1]+"=:")
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(encoded, ":"))
	if err != nil {
		return nil, fmt.Errorf("the signature is not base64: %w", err)
	}
	s := &Signature{Scheme: RFC9421, sig: sig}
	if k := rfcKeyID.FindStringSubmatch(m[4]); k != nil {
		s.KeyID = k[1]
	}
	lines := []string{}
	for _, q := range strings.Fields(m[3]) {
		n, err := strconv.Unquote(q)
		if err != nil {
			return nil, fmt.Errorf("unsupported component %s", q)
		}
		s.Covered = append(s.Covered, n)
		var v string
		switch n {
		case "@method":
			v = req.Method
		case "@target-uri":
			v = "https://" + host + req.URL.RequestURI()
		case "@authority":
			v = host
		case "@path":
			v = req.URL.EscapedPath()
		default:
			if strings.HasPrefix(n, "@") || req.Header.Get(n) == "" {
				return nil, fmt.Errorf("the signature covers %s, which is missing or unsupported", n)
			}
			v = strings.Join(req.Header.Values(n), ", ")
		}
		lines = append(lines, q+": "+v)
	}
	s.base = strings.Join(append(lines, `"@signature-params": `+m[2]), "\n")
	if body != nil && !strings.Contains(req.Header.Get("Content-Digest"), "sha-256=:"+digest(body)+":") {
		return nil, errors.New("Content-Digest does not match the body")
	}
	return s, nil
}

// Verify checks the signature with the signer's public key.
func (s *Signature) Verify(publicPEM string) error {
	return verifyRSA(publicPEM, s.base, s.sig)
}

func verifyRSA(publicPEM, message string, sig []byte) error {
	block, _ := pem.Decode([]byte(publicPEM))
	if block == nil {
		return errors.New("the public key is not PEM")
	}
	var pub any
	var err error
	if block.Type == "RSA PUBLIC KEY" {
		pub, err = x509.ParsePKCS1PublicKey(block.Bytes)
	} else {
		pub, err = x509.ParsePKIXPublicKey(block.Bytes)
	}
	if err != nil {
		return err
	}
	k, ok := pub.(*rsa.PublicKey)
	if !ok {
		return fmt.Errorf("the public key is a %T", pub)
	}
	sum := sha256.Sum256([]byte(message))
	return rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig)
}
