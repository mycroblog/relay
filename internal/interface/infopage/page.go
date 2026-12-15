// SPDX-License-Identifier: AGPL-3.0-only

// Package infopage serves the relay's public page (ADR-0009 §7): how to register the relay, how it takes new
// servers, who participates, whom to contact, what it keeps and for how long, and what does not arrive.
package infopage

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed" // the page and its style
	"encoding/base64"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/language"

	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/participation"
	domain "github.com/mycroblog/relay/internal/domain/participation"
)

// Participation is what the page reads of the participation module.
type Participation interface {
	Settings(ctx context.Context) (participation.Settings, error)
	Participants(ctx context.Context, a domain.Approval) ([]participation.Record, error)
}

// Intake is what the page reads of the intake module.
type Intake interface {
	Settings(ctx context.Context) (intake.Settings, error)
}

// Page serves the public page.
type Page struct {
	Host          string
	Contact       string // how to reach the operator; empty for none
	Participation Participation
	Intake        Intake
	Logger        *slog.Logger
}

// Register adds the page to the mux.
func (p *Page) Register(mux *http.ServeMux) { mux.HandleFunc("GET /{$}", p.serve) }

//go:embed page.html
var source string

//go:embed page.css
var style string

var page = template.Must(template.New("page").Parse(source))

// policy lets the browser load nothing but the page's own style.
var policy = func() string {
	h := sha256.Sum256([]byte(style))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(h[:]) +
		"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}()

var matcher = language.NewMatcher([]language.Tag{language.English, language.Japanese})

// languageOf picks the page's language: the one asked for in ?lang=, or the browser's.
func languageOf(r *http.Request) string {
	if l := r.URL.Query().Get("lang"); texts[l] != nil {
		return l
	}
	tags, _, err := language.ParseAcceptLanguage(r.Header.Get("Accept-Language"))
	if err != nil {
		return "en"
	}
	if _, i, _ := matcher.Match(tags...); i == 1 {
		return "ja"
	}
	return "en"
}

type data struct {
	Lang         string
	T            *text
	Style        template.CSS
	Name         string
	Host         string
	Summary      string
	Open         bool
	Contact      string
	ContactURL   string
	Participants []string
	Kept         []kept
}

// kept is something the relay keeps, and for how long.
type kept struct{ What, Long string }

func (p *Page) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Vary", "Accept-Language")
	d, err := p.data(r.Context(), languageOf(r))
	var b bytes.Buffer
	if err == nil {
		err = page.Execute(&b, d)
	}
	if err != nil {
		p.Logger.ErrorContext(r.Context(), "the public page", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", d.Lang)
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "public, max-age=60")
	_, _ = w.Write(b.Bytes())
}

func (p *Page) data(ctx context.Context, lang string) (data, error) {
	s, err := p.Participation.Settings(ctx)
	if err != nil {
		return data{}, err
	}
	in, err := p.Intake.Settings(ctx)
	if err != nil {
		return data{}, err
	}
	recs, err := p.Participation.Participants(ctx, domain.Accepted)
	if err != nil {
		return data{}, err
	}
	t := texts[lang]
	d := data{Lang: lang, T: t, Style: template.CSS(style), Name: s.DisplayName, Host: p.Host, Summary: s.Summary, //nolint:gosec // G203: the embedded style
		Open: s.JoinMode == domain.Open, Contact: p.Contact, ContactURL: contactURL(p.Contact)}
	if d.Name == "" {
		d.Name = p.Host
	}
	for _, r := range recs {
		d.Participants = append(d.Participants, r.Host)
	}
	slices.Sort(d.Participants)
	for _, k := range t.Keeps {
		d.Kept = append(d.Kept, kept{What: k.what, Long: k.long(t, in)})
	}
	return d, nil
}

// contactURL is the link of a contact that is a URL or a mail address; empty for any other.
func contactURL(c string) string {
	if u, err := url.Parse(c); err == nil && (u.Scheme == "https" || u.Scheme == "http" || u.Scheme == "mailto") {
		return c
	}
	if i := strings.IndexByte(c, '@'); i > 0 && !strings.ContainsAny(c, " /:") && strings.Count(c, "@") == 1 {
		return "mailto:" + c
	}
	return ""
}

// duration writes d in the language of t: in days when it is whole days, in hours otherwise.
func (t *text) duration(d time.Duration) string {
	if d%(24*time.Hour) == 0 {
		return t.count(int64(d/(24*time.Hour)), t.day)
	}
	return t.count(int64((d+time.Hour-1)/time.Hour), t.hour)
}
