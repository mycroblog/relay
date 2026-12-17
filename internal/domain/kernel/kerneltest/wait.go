// SPDX-License-Identifier: AGPL-3.0-only

package kerneltest

import (
	"testing"
	"time"
)

// The only waits of the tests (ADR-0010 §6). A test waits for something to happen, never for time to pass: how long it
// takes does not change the result. The limit only ends a test that would hang.
const (
	limit = 2 * time.Minute
	look  = 10 * time.Millisecond
)

// Eventually looks again and again until ok tells that what was to happen did.
func Eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); !ok(); time.Sleep(look) {
		if time.Since(start) > limit {
			t.Fatalf("not within %s: %s", limit, what)
		}
	}
}

// Receive waits for a value of the channel. One that is closed gives the zero value.
func Receive[T any](t testing.TB, what string, c <-chan T) T {
	t.Helper()
	return Either(t, what, c, nil)
}

// Either waits for a value of one of two channels.
func Either[T any](t testing.TB, what string, first, second <-chan T) T {
	t.Helper()
	select {
	case v := <-first:
		return v
	case v := <-second:
		return v
	case <-time.After(limit):
		t.Fatalf("not within %s: %s", limit, what)
		panic("unreachable")
	}
}
