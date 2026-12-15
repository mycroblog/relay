// SPDX-License-Identifier: AGPL-3.0-only

package admincli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mycroblog/relay/internal/interface/adminapi"
)

// printable keeps what other servers wrote from controlling the terminal or breaking the columns.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}

func row(w io.Writer, cells ...any) {
	s := make([]string, len(cells))
	for i, c := range cells {
		s[i] = printable(fmt.Sprint(c))
	}
	_, _ = fmt.Fprintln(w, strings.Join(s, "\t"))
}

func access(write bool) string {
	if write {
		return "read and write"
	}
	return "read"
}

func stamp(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func or(s *string) string {
	if s == nil || *s == "" {
		return "-"
	}
	return *s
}

func compact(v any) string {
	if v == nil {
		return "-"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(b)
}

func writeCondition(w io.Writer, c adminapi.Condition) {
	list := func(v *[]string) string {
		if v == nil || len(*v) == 0 {
			return "-"
		}
		return strings.Join(*v, ",")
	}
	row(w, "include-tags", list(c.IncludeTags))
	row(w, "exclude-tags", list(c.ExcludeTags))
	row(w, "include-langs", list(c.IncludeLangs))
	row(w, "exclude-langs", list(c.ExcludeLangs))
	row(w, "reject-unlabeled", c.RejectUnlabeled != nil && *c.RejectUnlabeled)
}

func writeSettings(w io.Writer, s adminapi.Settings) {
	row(w, "join-mode", s.JoinMode)
	row(w, "display-name", or(&s.DisplayName))
	row(w, "summary", or(&s.Summary))
	row(w, "retention", time.Duration(s.RetentionSeconds)*time.Second)
	row(w, "attribute-retention", time.Duration(s.AttributeRetentionSeconds)*time.Second)
	row(w, "log-limit", s.LogLimit)
	row(w, "width", s.Width)
	writeCondition(w, s.Condition)
}

func writeParticipants(w io.Writer, ps ...adminapi.Participant) {
	row(w, "HOST", "APPROVAL", "DELIVERY", "METHOD", "SOFTWARE", "SINCE")
	for _, p := range ps {
		software := or(p.Software)
		if p.SoftwareVersion != nil {
			software += " " + *p.SoftwareVersion
		}
		row(w, p.Host, p.Approval, or(&p.Delivery), p.Method, software, stamp(p.DeliveringSince))
	}
}

func writeDetail(w io.Writer, p adminapi.ParticipantDetail) {
	row(w, "host", p.Host)
	row(w, "actor", p.Actor)
	row(w, "inbox", p.Inbox)
	row(w, "method", p.Method)
	row(w, "software", strings.TrimSpace(or(p.Software)+" "+strings.TrimPrefix(or(p.SoftwareVersion), "-")))
	row(w, "approval", p.Approval)
	row(w, "delivery", or(&p.Delivery))
	row(w, "registered", stamp(&p.CreatedAt))
	row(w, "delivering since", stamp(p.DeliveringSince))
	row(w, "last response error", or(p.LastResponseError))
	writeCondition(w, p.Condition)
	s := p.Status
	row(w, "group", s.Group)
	row(w, "behind", s.Behind)
	row(w, "catching up alone", s.Detached)
	row(w, "last success", stamp(s.LastTaken))
	row(w, "last failure", stamp(s.LastFailed), or(s.LastFailure))
	if h := s.Health; h != nil {
		row(w, "failures in a row", h.Failures)
		row(w, "next try", stamp(h.NextTry))
	}
	for _, reason := range slices.Sorted(maps.Keys(s.GivenUp.Counts)) {
		row(w, "given up, "+reason, s.GivenUp.Counts[reason])
	}
	for _, g := range s.GivenUp.Recent {
		row(w, "given up at "+stamp(&g.At), string(g.Reason)+" "+or(g.Activity)+" "+or(g.Response))
	}
}

func writeKeys(w io.Writer, k adminapi.Keys) {
	row(w, "current", k.Current)
	row(w, "previous", or(k.Previous))
	for _, h := range k.Pending {
		row(w, "still on the previous key", h)
	}
}
