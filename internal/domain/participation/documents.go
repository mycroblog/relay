// SPDX-License-Identifier: AGPL-3.0-only

package participation

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrDocument means that a document is not what was expected.
var ErrDocument = errors.New("not a document of the expected form")

// ParseActor reads what joining needs of an actor document.
func ParseActor(doc []byte) (Actor, error) {
	var d struct {
		ID        string          `json:"id"`
		Type      json.RawMessage `json:"type"`
		Inbox     *string         `json:"inbox"` // Akkoma's relay actor has a null one
		Endpoints struct {
			SharedInbox string `json:"sharedInbox"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return Actor{}, fmt.Errorf("%w: %w", ErrDocument, err)
	}
	a := Actor{ID: d.ID, Type: firstString(d.Type), SharedInbox: d.Endpoints.SharedInbox}
	if d.Inbox != nil {
		a.Inbox = *d.Inbox
	}
	if a.ID == "" || a.Type == "" {
		return Actor{}, fmt.Errorf("%w: an actor without id or type", ErrDocument)
	}
	for _, u := range []string{a.Inbox, a.SharedInbox} {
		if u != "" && host(u) != host(a.ID) {
			return Actor{}, fmt.Errorf("%w: the inbox %s is not on the actor's host", ErrDocument, u)
		}
	}
	return a, nil
}

// firstString reads a JSON-LD value that is a string or an array of them.
func firstString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var ss []string
	if json.Unmarshal(raw, &ss) == nil && len(ss) > 0 {
		return ss[0]
	}
	return ""
}

// NodeinfoLink chooses the newest schema that a server's /.well-known/nodeinfo links to.
func NodeinfoLink(doc []byte) (string, error) {
	var d struct {
		Links []struct {
			Rel  string `json:"rel"`
			Href string `json:"href"`
		} `json:"links"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return "", fmt.Errorf("%w: %w", ErrDocument, err)
	}
	best, href := "", ""
	for _, l := range d.Links {
		v, ok := strings.CutPrefix(l.Rel, "http://nodeinfo.diaspora.software/ns/schema/")
		if ok && strings.HasPrefix(l.Href, "https://") && v > best {
			best, href = v, l.Href
		}
	}
	if href == "" {
		return "", fmt.Errorf("%w: no nodeinfo schema", ErrDocument)
	}
	return href, nil
}

// maxSoftwareField bounds what is kept of a name or version: it is shown to the operator as text.
const maxSoftwareField = 64

// ParseNodeinfo reads the software's name and version.
func ParseNodeinfo(doc []byte) (name, version string, err error) {
	var d struct {
		Software struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"software"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrDocument, err)
	}
	if d.Software.Name == "" {
		return "", "", fmt.Errorf("%w: no software name", ErrDocument)
	}
	return clip(d.Software.Name), clip(d.Software.Version), nil
}

func clip(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxSoftwareField {
		return string(r[:maxSoftwareField])
	}
	return s
}
