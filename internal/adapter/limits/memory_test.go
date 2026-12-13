// SPDX-License-Identifier: AGPL-3.0-only

package limits_test

import (
	"testing"
	"time"

	"github.com/mycroblog/relay/internal/adapter/limits"
	port "github.com/mycroblog/relay/internal/app/limits"
)

func TestMemory(t *testing.T) {
	now := time.Unix(0, 0)
	m := &limits.Memory{Now: func() time.Time { return now }}
	r := port.Rate{Burst: 2, Every: time.Second}
	allow := func(key string) bool { ok, _ := m.Allow(t.Context(), key, r); return ok }
	for i, want := range []bool{true, true, false} {
		if allow("a") != want {
			t.Fatalf("the burst, %d", i)
		}
	}
	if !allow("b") {
		t.Fatal("another key")
	}
	now = now.Add(time.Second)
	if !allow("a") || allow("a") {
		t.Fatal("one more a second")
	}
}
