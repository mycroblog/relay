// SPDX-License-Identifier: AGPL-3.0-only

package intake_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/domain/intake"
)

func TestCarried(t *testing.T) {
	a, ok := intake.Carried([]byte(`{"id":"https://a.example/c/1","type":"Create","actor":"https://a.example/u/1",
		"object":{"id":"https://a.example/n/1","type":"Note","tag":[{"type":"Hashtag","name":"#Go"},{"type":"Mention","name":"@x"}],
		"contentMap":{"en-US":"hi"}}}`))
	if !ok || len(a.Tags) != 1 || a.Tags[0] != "go" || len(a.Langs) != 1 || a.Langs[0] != "en" {
		t.Fatalf("%+v %t", a, ok)
	}
	if _, ok := intake.Carried([]byte(`{"id":"https://a.example/c/1","type":"Create","object":"https://a.example/n/1"}`)); ok {
		t.Fatal("a URI carries no attributes")
	}
}

func TestFetched(t *testing.T) {
	doc := []byte(`{"id":"https://a.example/n/1","type":"Note","attributedTo":"https://a.example/u/1",
		"tag":{"type":"Hashtag","name":"#Relay"},"contentMap":{"ja":"やあ"}}`)
	a, ok := intake.Fetched(doc, "https://a.example/n/1")
	if !ok || len(a.Tags) != 1 || a.Tags[0] != "relay" || a.Langs[0] != "ja" {
		t.Fatalf("%+v %t", a, ok)
	}
	for name, c := range map[string]struct {
		doc, uri string
	}{
		"another id":     {string(doc), "https://a.example/n/2"},
		"not a post":     {`{"id":"https://a.example/u/1","type":"Person"}`, "https://a.example/u/1"},
		"another's post": {`{"id":"https://a.example/n/1","type":"Note","attributedTo":"https://b.example/u/1"}`, "https://a.example/n/1"},
		"not a document": {`[]`, "https://a.example/n/1"},
		"not even JSON":  {`<html>`, "https://a.example/n/1"},
	} {
		if _, ok := intake.Fetched([]byte(c.doc), c.uri); ok {
			t.Errorf("%s: taken", name)
		}
	}
}
