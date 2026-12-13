// SPDX-License-Identifier: AGPL-3.0-only

package filter_test

import (
	"testing"

	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

func TestTag(t *testing.T) {
	for in, want := range map[string]string{
		"#Relay": "relay", "＃ＲＥＬＡＹ": "relay", "Straße": "strasse", " #café ": "café", "ｶﾌｪ": "カフェ", "#": "",
	} {
		if got := filter.Tag(in); got != want {
			t.Errorf("Tag(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLang(t *testing.T) {
	for in, want := range map[string]string{
		"en": "en", "en-US": "en", "EN_us": "en", "zh-Hant-TW": "zh", "ja": "ja", "und": "", "": "", "x-klingon": "", "tlh": "tlh",
	} {
		if got := filter.Lang(in); got != want {
			t.Errorf("Lang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAdmits(t *testing.T) {
	post := func(tags, langs []string) filter.Attributes { return filter.NewAttributes(tags, langs) }
	cases := []struct {
		name string
		c    filter.Condition
		a    filter.Attributes
		want bool
	}{
		{"empty admits all", filter.Condition{}, post([]string{"x"}, nil), true},
		{"included tag", filter.Condition{IncludeTags: []string{"#Go"}}, post([]string{"go"}, nil), true},
		{"no included tag", filter.Condition{IncludeTags: []string{"go"}}, post([]string{"rust"}, nil), false},
		{"excluded wins", filter.Condition{IncludeTags: []string{"go"}, ExcludeTags: []string{"spam"}}, post([]string{"go", "SPAM"}, nil), false},
		{"included language by base", filter.Condition{IncludeLangs: []string{"en"}}, post(nil, []string{"en-GB"}), true},
		{"other language", filter.Condition{IncludeLangs: []string{"en"}}, post(nil, []string{"ja"}), false},
		{"excluded language", filter.Condition{ExcludeLangs: []string{"ja-JP"}}, post(nil, []string{"ja", "en"}), false},
		{"unlabeled passes by default", filter.Condition{IncludeLangs: []string{"en"}}, post(nil, nil), true},
		{"unlabeled rejected", filter.Condition{RejectUnlabeled: true}, post(nil, nil), false},
		{"both conditions", filter.Condition{IncludeTags: []string{"go"}, IncludeLangs: []string{"en"}}, post([]string{"go"}, []string{"ja"}), false},
	}
	for _, c := range cases {
		if got := c.c.Normalized().Admits(c.a); got != c.want {
			t.Errorf("%s: Admits = %t", c.name, got)
		}
	}
}

func TestEmpty(t *testing.T) {
	if !(filter.Condition{}).Empty() || (filter.Condition{RejectUnlabeled: true}).Empty() {
		t.Fatal("Empty")
	}
}
