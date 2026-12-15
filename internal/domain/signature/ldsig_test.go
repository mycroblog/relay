// SPDX-License-Identifier: AGPL-3.0-only

package signature_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// fixture is an activity that a real server signed, captured by the interoperability stack, with its author's key.
type fixture struct {
	KeyID    string          `json:"keyId"`
	PEM      string          `json:"publicKeyPem"`
	Activity json.RawMessage `json:"activity"`
}

func fixtures(t *testing.T) map[string]fixture {
	t.Helper()
	paths, err := filepath.Glob("testdata/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no fixtures", err)
	}
	out := map[string]fixture{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var f fixture
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		out[strings.TrimSuffix(filepath.Base(p), ".json")] = f
	}
	return out
}

func TestVerifyLDRealSignatures(t *testing.T) {
	for name, f := range fixtures(t) {
		t.Run(name, func(t *testing.T) {
			s := signature.LDSignatureOf(f.Activity)
			if s == nil || s.Creator != f.KeyID {
				t.Fatalf("signature: %+v", s)
			}
			key, err := signature.ParsePublicKeyPEM(f.PEM)
			if err != nil {
				t.Fatal(err)
			}
			// At the time it was captured: a signature that expires does not hold for ever.
			at, err := time.Parse(time.RFC3339, s.Created)
			if err != nil {
				t.Fatal(err)
			}
			at = at.Add(time.Minute)
			v, err := signature.VerifyLD(f.Activity, key, at, signature.DefaultLimits)
			if v != signature.Valid {
				t.Fatalf("%s: %v", v, err)
			}
			// Any change of what the signature covers breaks it.
			var d map[string]any
			if err := json.Unmarshal(f.Activity, &d); err != nil {
				t.Fatal(err)
			}
			d["id"] = d["id"].(string) + "x"
			changed, _ := json.Marshal(d)
			if v, _ := signature.VerifyLD(changed, key, at, signature.DefaultLimits); v != signature.Invalid {
				t.Errorf("a changed id: %s", v)
			}
		})
	}
}

func TestVerifyLDUnverifiable(t *testing.T) {
	f := fixtures(t)["misskey-create"]
	key, err := signature.ParsePublicKeyPEM(f.PEM)
	if err != nil {
		t.Fatal(err)
	}
	unknown := bytes.Replace(f.Activity, []byte(`"https://w3id.org/security/v1"`), []byte(`"https://example.com/unknown-context"`), 1)
	if v, err := signature.VerifyLD(unknown, key, time.Now(), signature.DefaultLimits); v != signature.Unverifiable {
		t.Errorf("an unknown context: %s %v", v, err)
	}
	small := signature.DefaultLimits
	small.Bytes = 100
	if v, _ := signature.VerifyLD(f.Activity, key, time.Now(), small); v != signature.Unverifiable {
		t.Errorf("a document too large: %s", v)
	}
	// Many blank nodes of the same shape.
	var d map[string]any
	_ = json.Unmarshal(f.Activity, &d)
	var tags []any
	for range 200 {
		tags = append(tags, map[string]any{"type": "Hashtag", "name": "#x"})
	}
	d["tag"] = tags
	bomb, _ := json.Marshal(d)
	if v, err := signature.VerifyLD(bomb, key, time.Now(), signature.DefaultLimits); v != signature.Unverifiable {
		t.Errorf("many blank nodes: %s %v", v, err)
	}
	if v, _ := signature.VerifyLD([]byte(`{"type":"Create"}`), key, time.Now(), signature.DefaultLimits); v != signature.Absent {
		t.Errorf("unsigned: %s", v)
	}
}
