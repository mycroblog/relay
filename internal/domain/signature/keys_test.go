// SPDX-License-Identifier: AGPL-3.0-only

package signature_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"regexp"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/domain/signature"
)

func pemOf(t *testing.T, k any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestParsePrivateKeysPEM(t *testing.T) {
	a := key(t)
	b, _ := rsa.GenerateKey(rand.Reader, 2048)
	pkcs1 := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(b)}))

	keys, err := signature.ParsePrivateKeysPEM([]byte(pemOf(t, a) + "\n" + pkcs1))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || !keys[0].Equal(a) || !keys[1].Equal(b) {
		t.Fatal("the keys are not read in order")
	}

	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for name, in := range map[string]string{
		"empty":      "",
		"1024 bits":  pemOf(t, small),
		"ECDSA":      pemOf(t, ec),
		"twice":      pemOf(t, a) + pemOf(t, a),
		"trailing":   pemOf(t, a) + "garbage",
		"public key": func() string { s, _ := signature.PublicKeyPEM(&a.PublicKey); return s }(),
	} {
		if _, err := signature.ParsePrivateKeysPEM([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestKeyID(t *testing.T) {
	a := key(t)
	b, _ := rsa.GenerateKey(rand.Reader, 2048)
	ida := signature.KeyID("https://relay.example/actor", &a.PublicKey)
	if !regexp.MustCompile(`^https://relay\.example/actor#key-[0-9a-f]{16}$`).MatchString(ida) {
		t.Errorf("%s", ida)
	}
	if ida != signature.KeyID("https://relay.example/actor", &a.PublicKey) {
		t.Error("not stable")
	}
	if ida == signature.KeyID("https://relay.example/actor", &b.PublicKey) {
		t.Error("two keys, one ID")
	}
	// The public key read back from its PEM has the same ID.
	s, _ := signature.PublicKeyPEM(&a.PublicKey)
	pub, err := signature.ParsePublicKeyPEM(s)
	if err != nil || signature.KeyID("https://relay.example/actor", pub) != ida || !strings.HasPrefix(s, "-----BEGIN PUBLIC KEY-----") {
		t.Errorf("%v", err)
	}
}
