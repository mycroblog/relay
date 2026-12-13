// SPDX-License-Identifier: AGPL-3.0-only

package signature

// Verdict is what the check of an author's signature found (ADR-0005 §4). Only Valid lets the relay hand the
// original to a receiver that needs the author's signature (ADR-0007).
type Verdict string

// The verdicts.
const (
	Absent       Verdict = "absent"       // there is no such signature
	Valid        Verdict = "valid"        // it verifies with the author's key
	Invalid      Verdict = "invalid"      // it does not verify
	Unverifiable Verdict = "unverifiable" // it cannot be checked: an unknown context, or beyond the limits
)
