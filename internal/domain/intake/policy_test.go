// SPDX-License-Identifier: AGPL-3.0-only

package intake_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/mycroblog/relay/internal/domain/intake"
	"github.com/mycroblog/relay/internal/domain/kernel"
	"github.com/mycroblog/relay/internal/domain/kernel/filter"
)

func TestDecide(t *testing.T) {
	en := filter.NewAttributes([]string{"go"}, []string{"en"})
	onlyJA := filter.Condition{IncludeLangs: []string{"ja"}}.Normalized()
	cases := []struct {
		name    string
		d       intake.Decision
		k       intake.Known
		c       filter.Condition
		blocked bool
		want    intake.Drop
	}{
		{"create", intake.Decision{Kind: kernel.Create, Post: &en}, intake.Known{}, filter.Condition{}, false, ""},
		{"create after its delete", intake.Decision{Kind: kernel.Create}, intake.Known{PostDeleted: true}, filter.Condition{}, false, intake.Overtaken},
		{"edit after the account's delete", intake.Decision{Kind: kernel.Update}, intake.Known{AuthorDeleted: true}, filter.Condition{}, false, intake.Overtaken},
		{"profile after the account's delete", intake.Decision{Kind: kernel.ActorUpdate}, intake.Known{AuthorDeleted: true}, filter.Condition{}, false, intake.Overtaken},
		{"delete after delete", intake.Decision{Kind: kernel.Delete}, intake.Known{PostDeleted: true}, filter.Condition{}, false, ""},
		{"boost of a blocked domain", intake.Decision{Kind: kernel.Boost}, intake.Known{}, filter.Condition{}, true, intake.Blocked},
		{"fails the condition", intake.Decision{Kind: kernel.Create, Post: &en}, intake.Known{}, onlyJA, false, intake.Condition},
		{"a URI is judged later", intake.Decision{Kind: kernel.Create}, intake.Known{}, onlyJA, false, ""},
		{"an edit is judged later", intake.Decision{Kind: kernel.Update, Post: &en}, intake.Known{}, onlyJA, false, ""},
	}
	for _, c := range cases {
		if got := intake.Decide(c.d, c.k, c.c, c.blocked); got != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestMarks(t *testing.T) {
	post, actor := "https://a.example/notes/1", alice
	for kind, want := range map[kernel.Kind][]intake.Mark{
		kernel.Delete:      {{Kind: intake.DeletedPost, URI: post}},
		kernel.ActorDelete: {{Kind: intake.DeletedAuthor, URI: actor}},
		kernel.Create:      {{Kind: intake.RelayedPost, URI: post}},
		kernel.Boost:       {{Kind: intake.RelayedPost, URI: post}},
		kernel.Update:      nil,
		kernel.Like:        nil,
	} {
		d := intake.Decision{Kind: kind, Actor: actor, Object: post}
		if kind == kernel.ActorDelete {
			d.Object = actor
		}
		if got := intake.Marks(d); !slices.Equal(got, want) {
			t.Errorf("%s: %v", kind, got)
		}
	}
}

func TestRecord(t *testing.T) {
	d := intake.Decision{Kind: kernel.Boost, Activity: "https://a.example/b/1", Actor: alice, Object: "https://b.example/n/1", Visibility: kernel.Public}
	r := intake.Record(d, intake.Known{Relayed: true}, "a.example", kernel.Signatures{LD: kernel.Absent, Proof: kernel.Absent}, []byte("{}"))
	if !r.Relayed || r.Partition != kernel.PartitionOf(alice) || r.Sender != "a.example" || r.Kind != kernel.Boost {
		t.Fatalf("%+v", r)
	}
	d.Kind = kernel.Like
	if r := intake.Record(d, intake.Known{Relayed: true}, "a.example", kernel.Signatures{}, nil); r.Relayed {
		t.Fatal("a like is not a relayed post")
	}
	d.Kind = kernel.Update
	if r := intake.Record(d, intake.Known{Relayed: true, Create: "https://a.example/c"}, "a.example", kernel.Signatures{}, nil); r.Create != "https://a.example/c" {
		t.Fatal(r.Create)
	}
	if m := intake.Marks(intake.Decision{Kind: kernel.Create, Activity: "https://a.example/c", Object: "https://a.example/n"}); m[0].Value != "https://a.example/c" {
		t.Fatal(m)
	}
}

func TestPartitionOf(t *testing.T) {
	seen := map[int]bool{}
	for i := range 1000 {
		p := kernel.PartitionOf("https://a.example/users/" + string(rune('a'+i%26)) + string(rune('0'+i/26%10)) + string(rune('0'+i/260)))
		if p < 0 || p >= kernel.Partitions {
			t.Fatal(p)
		}
		seen[p] = true
	}
	if len(seen) < kernel.Partitions/2 || kernel.PartitionOf(alice) != kernel.PartitionOf(strings.Clone(alice)) {
		t.Fatalf("%d partitions used", len(seen))
	}
}
