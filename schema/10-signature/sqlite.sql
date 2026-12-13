-- SPDX-License-Identifier: AGPL-3.0-only
-- The signature module (ADR-0005). Times are RFC 3339 text in UTC.

-- The keys of other servers, as their owners published them. A key stays when it cannot be fetched again: a
-- deleted account's Delete is verified with it (ADR-0005 §2, FR-303).
CREATE TABLE remote_keys (
  key_id TEXT PRIMARY KEY CHECK (key_id <> ''),
  owner TEXT NOT NULL CHECK (owner <> ''),
  host TEXT NOT NULL CHECK (host <> ''),
  format TEXT NOT NULL CHECK (format IN ('pem', 'multikey')),
  material TEXT NOT NULL CHECK (material <> ''),
  fetched_at TEXT NOT NULL
) STRICT;

CREATE INDEX remote_keys_owner ON remote_keys (owner);

-- The form of HTTP signature that each host took last; draft-cavage until a host refuses it (ADR-0005 §3).
CREATE TABLE peer_schemes (
  host TEXT PRIMARY KEY CHECK (host <> ''),
  scheme TEXT NOT NULL CHECK (scheme IN ('draft-cavage', 'rfc9421')),
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;
