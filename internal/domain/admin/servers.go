// SPDX-License-Identifier: AGPL-3.0-only

package admin

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Method is how a participant's administrator shows that they are one with their account (ADR-0009 §4).
type Method string

// The methods.
const (
	OAuth  Method = "oauth"  // the Mastodon API's OAuth: Mastodon, Akkoma, GoToSocial, my
	MiAuth Method = "miauth" // Misskey
)

// Administrator of the Mastodon API's role permissions: it holds every other (docs.joinmastodon.org).
const mastodonAdministrator = 0x1

// mastodonAccount is what the relay reads of verify_credentials.
type mastodonAccount struct {
	Role *struct {
		Permissions json.RawMessage `json:"permissions"` // a string of a number; a number in some servers
	} `json:"role"`
	Pleroma *struct {
		IsAdmin bool `json:"is_admin"`
	} `json:"pleroma"`
	Permissions []string `json:"permissions"` // my
	Username    string   `json:"username"`
	Acct        string   `json:"acct"`
}

// MastodonAdministrator reads the account that verify_credentials returns, and reports whether it has full
// authority over its server, and its name (ADR-0009 §4): the Administrator permission of its role for Mastodon
// and GoToSocial, pleroma.is_admin for Akkoma, and manage_roles for my, whose holder may give themselves any
// permission. Moderators and other partial roles are not.
func MastodonAdministrator(body []byte) (admin bool, name string, err error) {
	var a mastodonAccount
	if err := json.Unmarshal(body, &a); err != nil {
		return false, "", fmt.Errorf("the account: %w", err)
	}
	name = a.Username
	if a.Pleroma != nil && a.Pleroma.IsAdmin {
		return true, name, nil
	}
	if slices.Contains(a.Permissions, "manage_roles") {
		return true, name, nil
	}
	if a.Role != nil && len(a.Role.Permissions) > 0 {
		s := strings.Trim(string(a.Role.Permissions), `"`)
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return false, name, fmt.Errorf("the role's permissions %q: %w", s, err)
		}
		return n&mastodonAdministrator != 0, name, nil
	}
	return false, name, nil
}

// MisskeyAdministrator reads the user that Misskey's i returns: isAdmin (ADR-0009 §4).
func MisskeyAdministrator(body []byte) (admin bool, name string, err error) {
	var u struct {
		Username string `json:"username"`
		IsAdmin  bool   `json:"isAdmin"`
	}
	if err := json.Unmarshal(body, &u); err != nil {
		return false, "", fmt.Errorf("the user: %w", err)
	}
	return u.IsAdmin, u.Username, nil
}

// Scope is the narrowest scope that reads the account: profile where the server offers it, read:accounts where
// not (ADR-0009 §4).
func Scope(supported []string) string {
	if slices.Contains(supported, "profile") {
		return "profile"
	}
	return "read:accounts"
}

// MiAuthPermission is what the relay asks of Misskey.
const MiAuthPermission = "read:account"

// ProofName is the DNS name whose TXT record proves a domain (ADR-0009 §4).
func ProofName(host string) string { return "_mycroblog-relay." + host }

// ProofURL is the address that proves a domain: it names the relay, so that one server may prove itself to
// several relays.
func ProofURL(host, relayHost string) string {
	return "https://" + host + "/.well-known/mycroblog-relay/" + relayHost + ".txt"
}

// ProofHolds reports whether what was published holds the value: a TXT record's text, or the file, whose
// surrounding white space does not count.
func ProofHolds(published []string, value string) bool {
	if value == "" {
		return false
	}
	for _, p := range published {
		if strings.TrimSpace(p) == value {
			return true
		}
	}
	return false
}
