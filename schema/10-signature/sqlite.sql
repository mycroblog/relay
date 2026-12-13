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
