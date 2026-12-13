// SPDX-License-Identifier: AGPL-3.0-only

package participation

import "strings"

// NormalizeDomain is a domain as blocks compare it: lower case, without a trailing dot.
func NormalizeDomain(d string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(d)), ".")
}

// Blocked reports whether a host is under one of the blocked domains: the domain itself or a subdomain of it
// (ADR-0006 §3). The blocks are normalized.
func Blocked(host string, blocks []string) bool {
	h := NormalizeDomain(host)
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[i:], "]") {
		h = h[:i] // the port
	}
	for _, b := range blocks {
		if b != "" && (h == b || strings.HasSuffix(h, "."+b)) {
			return true
		}
	}
	return false
}
