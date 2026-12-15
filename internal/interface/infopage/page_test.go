// SPDX-License-Identifier: AGPL-3.0-only

package infopage_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/app/intake"
	"github.com/mycroblog/relay/internal/app/participation"
	domain "github.com/mycroblog/relay/internal/domain/participation"
	"github.com/mycroblog/relay/internal/interface/infopage"
)

type people struct{ settings participation.Settings }

func (p people) Settings(context.Context) (participation.Settings, error) { return p.settings, nil }
func (p people) Participants(_ context.Context, a domain.Approval) ([]participation.Record, error) {
	if a != domain.Accepted {
		return nil, nil
	}
	return []participation.Record{{Participant: domain.Participant{Host: "b.example"}}, {Participant: domain.Participant{Host: "a.example"}}}, nil
}

type posts struct{}

func (posts) Settings(context.Context) (intake.Settings, error) { return intake.DefaultSettings, nil }

func TestPage(t *testing.T) {
	get := func(p infopage.Page, path, lang string) string {
		p.Host, p.Intake = "relay.example", posts{}
		mux := http.NewServeMux()
		p.Register(mux)
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	open := infopage.Page{Contact: "@op@social.example", Participation: people{participation.Settings{JoinMode: domain.Open, DisplayName: "The <relay>", Summary: "<script>x</script>"}}}
	closed := infopage.Page{Participation: people{participation.Settings{JoinMode: domain.ByApproval}}}
	for _, c := range []struct {
		page       infopage.Page
		path, lang string
		want, not  []string
	}{
		{open, "/", "ja,en;q=0.5", []string{`lang="ja"`, "どのサーバーも参加できます", "最長 3 日", "最長 4 日", "最長 30 日", "https://relay.example/inbox",
			"The &lt;relay&gt;", "&lt;script&gt;", "@op@social.example", "参加サーバー (2)"}, []string{"<script>", "mailto:"}},
		{open, "/", "fr", []string{`lang="en"`, "at most 3 days"}, nil},
		{open, "/?lang=en", "ja", []string{`lang="en"`, "Any server may participate"}, nil},
		{closed, "/?lang=ja", "", []string{"運営者の承認"}, []string{"連絡先"}},
	} {
		body := get(c.page, c.path, c.lang)
		for _, s := range c.want {
			if !strings.Contains(body, s) {
				t.Errorf("%s in %q: no %q", c.path, c.lang, s)
			}
		}
		for _, s := range c.not {
			if strings.Contains(body, s) {
				t.Errorf("%s in %q: %q", c.path, c.lang, s)
			}
		}
		if a, b := strings.Index(body, ">a.example<"), strings.Index(body, ">b.example<"); a < 0 || b < a {
			t.Errorf("the participants: %d %d", a, b)
		}
	}
	if body := get(infopage.Page{Contact: "javascript:alert(1)", Participation: closed.Participation}, "/", "en"); strings.Contains(body, `href="javascript`) {
		t.Error("a contact that is a script")
	}
}
