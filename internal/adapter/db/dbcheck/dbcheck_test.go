// SPDX-License-Identifier: AGPL-3.0-only

package dbcheck_test

import (
	"errors"
	"testing"

	"github.com/mycroblog/relay/internal/adapter/db/dbcheck"
	"github.com/mycroblog/relay/schema"
)

func TestVersion(t *testing.T) {
	for _, c := range []struct {
		v     int64
		found bool
		ok    bool
	}{
		{0, false, false}, {schema.Version - 1, true, false}, {schema.Version, true, true}, {schema.Version + 1, true, true}, {schema.Version + 2, true, false},
	} {
		err := dbcheck.Version(c.v, c.found)
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, dbcheck.ErrSchema)) {
			t.Errorf("version %d (found %t): %v", c.v, c.found, err)
		}
	}
}
