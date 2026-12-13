// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"net/http"
	"strconv"
	"time"
)

// Outcome is what a try to send a record found (behavior.md §5.3).
type Outcome int

// The outcomes.
const (
	Delivered Outcome = iota
	// Unwell means that the receiver is not well now: it could not be reached, timed out, or asked to wait. The
	// record is sent again later, in order.
	Unwell
	// Refused means that the receiver refused this record for good: it is given up, and the next is sent.
	Refused
)

// Result is the outcome of a try, and how long the receiver asked to wait.
type Result struct {
	Outcome    Outcome
	RetryAfter time.Duration
	Reason     string // for a refusal: the status, or what refused it
}

// Classify reads the answer to a try: the status, 0 when there was none. The sender already tried the other
// scheme of signatures after a 400 or 401 (ADR-0005 §3).
func Classify(status int, retryAfter time.Duration) Result {
	switch {
	case status >= 200 && status < 300:
		return Result{Outcome: Delivered}
	case status == 0, status == http.StatusRequestTimeout, status == http.StatusTooManyRequests,
		status >= 500 && status != http.StatusNotImplemented:
		return Result{Outcome: Unwell, RetryAfter: retryAfter}
	}
	return Result{Outcome: Refused, Reason: "status " + strconv.Itoa(status)}
}
