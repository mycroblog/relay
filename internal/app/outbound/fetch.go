// SPDX-License-Identifier: AGPL-3.0-only

package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/mycroblog/relay/internal/domain/signature"
)

// Accept asks for an ActivityPub document.
const Accept = `application/activity+json, application/ld+json; profile="https://www.w3.org/ns/activitystreams"`

// The failures of a fetch, besides those of the client.
var (
	// ErrStatus: the server answered, but not with the document. Status tells which answer.
	ErrStatus = errors.New("the server did not return the document")
	// ErrDocument: what came back is not an ActivityPub document from the host it claims.
	ErrDocument = errors.New("not a document of its host")
)

// StatusError is an answer that is not the document.
type StatusError struct{ Status int }

func (e *StatusError) Error() string { return fmt.Sprintf("%v: %d", ErrStatus, e.Status) }
func (e *StatusError) Unwrap() error { return ErrStatus }

// Document is a fetched ActivityPub document.
type Document struct {
	ID   string
	Body []byte
}

// Fetcher gets ActivityPub documents with a GET that the relay signs: Mastodon in secure mode answers nothing
// else.
type Fetcher struct {
	Client Client
	// Key is the relay's key in use.
	Key     func() signature.Signer
	Schemes Schemes
	Now     func() time.Time
}

// Fetch gets the document at raw. The document's id must be on the host that the last response came from
// (ADR-0012 §4).
func (f *Fetcher) Fetch(ctx context.Context, raw string) (Document, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Document{}, fmt.Errorf("%w: %w", ErrForbidden, err)
	}
	u.Fragment = ""
	res, err := signedWithFallback(ctx, f.Schemes, u.Hostname(), func(scheme signature.Scheme) (*Response, error) {
		return f.get(ctx, u, scheme)
	})
	if err != nil {
		return Document{}, err
	}
	if res.Status != http.StatusOK {
		return Document{}, &StatusError{Status: res.Status}
	}
	if mt, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); mt != "application/activity+json" && mt != "application/ld+json" && mt != "application/json" {
		return Document{}, fmt.Errorf("%w: the content type %q", ErrDocument, mt)
	}
	var d struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body, &d); err != nil {
		return Document{}, fmt.Errorf("%w: %w", ErrDocument, err)
	}
	if !signature.SameHost(d.ID, res.URL.String()) {
		return Document{}, fmt.Errorf("%w: the document %q came from %s", ErrDocument, d.ID, res.URL.Host)
	}
	return Document{ID: d.ID, Body: res.Body}, nil
}

func (f *Fetcher) get(ctx context.Context, u *url.URL, scheme signature.Scheme) (*Response, error) {
	h, err := signature.Sign(signature.Outgoing{Method: http.MethodGet, URL: u, Now: f.Now()}, f.Key(), scheme)
	if err != nil {
		return nil, err
	}
	h.Set("Accept", Accept)
	return f.Client.Do(ctx, Request{Purpose: Fetch, Method: http.MethodGet, URL: u, Header: h})
}

// signedWithFallback sends a request signed in the form the host took last and, when the host answers 400 or 401,
// once more in the other form; it remembers the form that the host took (ADR-0005 §3).
func signedWithFallback(ctx context.Context, schemes Schemes, host string, send func(signature.Scheme) (*Response, error)) (*Response, error) {
	scheme, err := schemes.Scheme(ctx, host)
	if err != nil {
		return nil, err
	}
	res, err := send(scheme)
	if err != nil {
		return nil, err
	}
	if res.Status != http.StatusUnauthorized && res.Status != http.StatusBadRequest {
		return res, nil
	}
	other := scheme.Other()
	retried, err := send(other)
	if err != nil {
		return nil, err
	}
	if retried.Status/100 == 2 {
		if err := schemes.Remember(ctx, host, other); err != nil {
			return nil, err
		}
	}
	return retried, nil
}
