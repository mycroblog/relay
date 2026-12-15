// SPDX-License-Identifier: AGPL-3.0-only

package admintest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

// Authenticator is a passkey authenticator in software: it answers the relay's options as a browser would pass
// on a platform authenticator's answers, with one discoverable ES256 credential per user.
type Authenticator struct {
	Origin string
	keys   map[string]*credential // by user handle
	// Counter makes the authenticator count its signatures; a passkey that syncs counts none.
	Counter bool
}

type credential struct {
	id     []byte
	handle []byte
	key    *ecdsa.PrivateKey
	count  uint32
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// options reads the options as the browser receives them.
func options(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var o struct {
		PublicKey map[string]any `json:"publicKey"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	return o.PublicKey
}

func (a *Authenticator) clientData(kind, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": a.Origin, "crossOrigin": false})
	return b
}

func authData(rpID string, flags byte, count uint32, attested []byte) []byte {
	h := sha256.Sum256([]byte(rpID))
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, count)
	return append(out, attested...)
}

// The flags of the authenticator's data.
const (
	flagUP = 0x01 // the user was present
	flagUV = 0x04 // and verified
	flagAT = 0x40 // a credential is attested
)

// Create answers navigator.credentials.create with the relay's options, as JSON.
func (a *Authenticator) Create(t *testing.T, opts any) []byte {
	t.Helper()
	o := options(t, opts)
	rp, _ := o["rp"].(map[string]any)
	u, _ := o["user"].(map[string]any)
	rpID, _ := rp["id"].(string)
	handle := unb64(t, u["id"].(string))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const idLen = 32
	c := &credential{id: make([]byte, idLen), handle: handle, key: key}
	_, _ = rand.Read(c.id)
	if a.keys == nil {
		a.keys = map[string]*credential{}
	}
	a.keys[string(handle)] = c
	pub, err := key.PublicKey.Bytes() // 0x04 || x || y
	if err != nil {
		t.Fatal(err)
	}
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: pub[1:33], -3: pub[33:]})
	if err != nil {
		t.Fatal(err)
	}
	attested := make([]byte, 16) // a zero AAGUID
	attested = binary.BigEndian.AppendUint16(attested, idLen)
	attested = append(attested, c.id...)
	attested = append(attested, cose...)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": authData(rpID, flagUP|flagUV|flagAT, 0, attested)})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{
		"id": b64(c.id), "rawId": b64(c.id), "type": "public-key", "authenticatorAttachment": "platform",
		"response": map[string]any{
			"clientDataJSON": b64(a.clientData("webauthn.create", o["challenge"].(string))), "attestationObject": b64(att),
			"transports": []string{"internal"},
		},
		"clientExtensionResults": map[string]any{},
	})
	return b
}

// Get answers navigator.credentials.get with the relay's options for the user's credential, as JSON.
func (a *Authenticator) Get(t *testing.T, opts any, handle []byte) []byte {
	t.Helper()
	c, ok := a.keys[string(handle)]
	if !ok {
		t.Fatal("no credential for the user")
	}
	return a.get(t, opts, c)
}

// GetAny answers with the only credential the authenticator holds.
func (a *Authenticator) GetAny(t *testing.T, opts any) []byte {
	t.Helper()
	if len(a.keys) != 1 {
		t.Fatalf("%d credentials", len(a.keys))
	}
	for _, c := range a.keys {
		return a.get(t, opts, c)
	}
	return nil
}

func (a *Authenticator) get(t *testing.T, opts any, c *credential) []byte {
	o := options(t, opts)
	rpID, _ := o["rpId"].(string)
	if a.Counter {
		c.count++
	}
	data := authData(rpID, flagUP|flagUV, c.count, nil)
	client := a.clientData("webauthn.get", o["challenge"].(string))
	sum := sha256.Sum256(client)
	digest := sha256.Sum256(append(append([]byte{}, data...), sum[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, c.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{
		"id": b64(c.id), "rawId": b64(c.id), "type": "public-key", "authenticatorAttachment": "platform",
		"response": map[string]any{
			"clientDataJSON": b64(client), "authenticatorData": b64(data), "signature": b64(sig), "userHandle": b64(c.handle),
		},
		"clientExtensionResults": map[string]any{},
	})
	return b
}

// Rewind sets the counter of every credential back, as a cloned authenticator would.
func (a *Authenticator) Rewind() {
	for _, c := range a.keys {
		c.count = 0
	}
}
