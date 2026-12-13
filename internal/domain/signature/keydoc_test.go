// SPDX-License-Identifier: AGPL-3.0-only

package signature_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// The documents that the keys of real servers led to, captured by the interoperability stack.
func TestFindKeyRealServers(t *testing.T) {
	for _, name := range []string{"mastodon", "misskey", "gotosocial", "akkoma", "my"} {
		keyID, err := os.ReadFile("testdata/keys/" + name + ".keyid")
		if err != nil {
			t.Fatal(err)
		}
		doc, err := os.ReadFile("testdata/keys/" + name + ".key.json")
		if err != nil {
			t.Fatal(err)
		}
		k, err := signature.FindKey(doc, string(keyID))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !k.Confirmed || k.Format != signature.PEM || !signature.SameHost(k.Owner, string(keyID)) {
			t.Errorf("%s: %+v", name, k)
		}
		if _, err := signature.FindKey(doc, string(keyID)+"x"); !errors.Is(err, signature.ErrNoKey) {
			t.Errorf("%s: another ID: %v", name, err)
		}
	}
	// my publishes an Ed25519 Multikey for FEP-8b32 too.
	doc, _ := os.ReadFile("testdata/keys/my.key.json")
	var d struct {
		ID              string `json:"id"`
		AssertionMethod []struct {
			ID string `json:"id"`
		} `json:"assertionMethod"`
	}
	_ = json.Unmarshal(doc, &d)
	k, err := signature.FindKey(doc, d.AssertionMethod[0].ID)
	if err != nil || k.Format != signature.Multikey || k.Owner != d.ID || !k.Confirmed {
		t.Errorf("my's Multikey: %+v %v", k, err)
	}
}

func TestKeyAlone(t *testing.T) {
	actor, _ := os.ReadFile("testdata/keys/mastodon.key.json")
	var a struct {
		ID        string `json:"id"`
		PublicKey struct {
			ID  string `json:"id"`
			PEM string `json:"publicKeyPem"`
		} `json:"publicKey"`
	}
	_ = json.Unmarshal(actor, &a)
	alone, _ := json.Marshal(map[string]string{"id": a.PublicKey.ID, "type": "Key", "owner": a.ID, "publicKeyPem": a.PublicKey.PEM})
	k, err := signature.FindKey(alone, a.PublicKey.ID)
	if err != nil || k.Confirmed || k.Owner != a.ID {
		t.Fatalf("%+v %v", k, err)
	}
	if _, err := signature.ConfirmKey(actor, k.PublicKey); err != nil {
		t.Errorf("the owner lists the key: %v", err)
	}
	other := k.PublicKey
	other.ID += "x"
	if _, err := signature.ConfirmKey(actor, other); !errors.Is(err, signature.ErrNoKey) {
		t.Errorf("the owner does not list the key: %v", err)
	}
	misskey, _ := os.ReadFile("testdata/keys/misskey.key.json")
	if _, err := signature.ConfirmKey(misskey, k.PublicKey); err == nil {
		t.Error("another actor confirms the key")
	}
	// A key on one host claiming an owner on another.
	foreign := strings.Replace(string(alone), `"owner":"https://mastodon.test/`, `"owner":"https://evil.test/`, 1)
	if _, err := signature.FindKey([]byte(foreign), a.PublicKey.ID); err == nil {
		t.Error("an owner on another host")
	}
}
