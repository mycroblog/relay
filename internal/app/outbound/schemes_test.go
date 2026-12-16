// SPDX-License-Identifier: AGPL-3.0-only

package outbound_test

import (
	"context"
	"testing"

	"github.com/mycroblog/relay/internal/app/outbound"
	"github.com/mycroblog/relay/internal/domain/signature"
)

type counted struct {
	outbound.MemorySchemes
	reads int
}

func (c *counted) Scheme(ctx context.Context, host string) (signature.Scheme, error) {
	c.reads++
	return c.MemorySchemes.Scheme(ctx, host)
}

func TestCachedSchemes(t *testing.T) {
	in := &counted{}
	c := &outbound.CachedSchemes{Schemes: in}
	want := func(host string, w signature.Scheme, reads int) {
		t.Helper()
		if s, err := c.Scheme(t.Context(), host); err != nil || s != w || in.reads != reads {
			t.Fatalf("%s: %s %v after %d reads", host, s, err, in.reads)
		}
	}
	want("a.example", signature.Cavage, 1)
	want("a.example", signature.Cavage, 1)
	if err := c.Remember(t.Context(), "a.example", signature.RFC9421); err != nil {
		t.Fatal(err)
	}
	want("a.example", signature.RFC9421, 1)
	want("b.example", signature.Cavage, 2)
}
