// SPDX-License-Identifier: AGPL-3.0-only

// Package filter holds the conditions on the posts that are relayed, and the attributes of a post that they read
// (ADR-0008 §1). The relay's condition and each participant's have the same form.
package filter

import (
	"slices"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

// Condition is a condition on posts. An empty list does not limit; the lists that exclude win over those that
// include, and a post must pass both the hashtags and the languages.
type Condition struct {
	IncludeTags  []string `json:"include_tags"`
	ExcludeTags  []string `json:"exclude_tags"`
	IncludeLangs []string `json:"include_langs"`
	ExcludeLangs []string `json:"exclude_langs"`
	// RejectUnlabeled makes a post without a language fail the condition on languages; by default it passes.
	RejectUnlabeled bool `json:"reject_unlabeled"`
}

// Attributes are what a condition reads of a post.
type Attributes struct {
	Tags  []string // normalized
	Langs []string // normalized; empty when the post names none
}

// Empty reports whether the condition limits nothing.
func (c Condition) Empty() bool {
	return len(c.IncludeTags) == 0 && len(c.ExcludeTags) == 0 && len(c.IncludeLangs) == 0 &&
		len(c.ExcludeLangs) == 0 && !c.RejectUnlabeled
}

// Normalized returns the condition with its hashtags and languages normalized, sorted and without duplicates.
func (c Condition) Normalized() Condition {
	return Condition{
		IncludeTags: normalizeAll(c.IncludeTags, Tag), ExcludeTags: normalizeAll(c.ExcludeTags, Tag),
		IncludeLangs: normalizeAll(c.IncludeLangs, Lang), ExcludeLangs: normalizeAll(c.ExcludeLangs, Lang),
		RejectUnlabeled: c.RejectUnlabeled,
	}
}

// Admits reports whether a post with the attributes passes the condition. The condition must be normalized.
func (c Condition) Admits(a Attributes) bool {
	if overlaps(c.ExcludeTags, a.Tags) || overlaps(c.ExcludeLangs, a.Langs) {
		return false
	}
	if len(c.IncludeTags) > 0 && !overlaps(c.IncludeTags, a.Tags) {
		return false
	}
	if len(a.Langs) == 0 {
		return !c.RejectUnlabeled
	}
	return len(c.IncludeLangs) == 0 || overlaps(c.IncludeLangs, a.Langs)
}

func overlaps(a, b []string) bool {
	return slices.ContainsFunc(a, func(s string) bool { return slices.Contains(b, s) })
}

var fold = cases.Fold()

// Tag normalizes a hashtag: without its #, in Unicode NFKC, and with its case folded (ADR-0008 §1).
func Tag(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "#")
	s = strings.TrimPrefix(s, "＃")
	return norm.NFKC.String(fold.String(norm.NFKC.String(s)))
}

// Lang normalizes a language tag to its language part, without region or script: "en-US" is "en", "zh-Hant-TW"
// is "zh". It returns "" for an empty or undetermined tag.
func Lang(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if t, err := language.Parse(s); err == nil {
		if b, conf := t.Base(); conf == language.Exact && b.String() != "und" {
			return b.String()
		}
		return ""
	}
	base, _, _ := strings.Cut(strings.ReplaceAll(s, "_", "-"), "-")
	base = strings.ToLower(base)
	if base == "und" {
		return ""
	}
	return base
}

func normalizeAll(in []string, f func(string) string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if n := f(s); n != "" {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// NewAttributes normalizes the hashtags and languages read from a post.
func NewAttributes(tags, langs []string) Attributes {
	return Attributes{Tags: normalizeAll(tags, Tag), Langs: normalizeAll(langs, Lang)}
}
