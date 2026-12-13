-- SPDX-License-Identifier: AGPL-3.0-only
-- The signature module (ADR-0005).

-- The keys of other servers, as their owners published them. A key stays when it cannot be fetched again: a
-- deleted account's Delete is verified with it (ADR-0005 §2, FR-303).
CREATE TABLE remote_keys (
  key_id text PRIMARY KEY CHECK (key_id <> ''),
  owner text NOT NULL CHECK (owner <> ''),
  host text NOT NULL CHECK (host <> ''),
  format text NOT NULL CHECK (format IN ('pem', 'multikey')),
  material text NOT NULL CHECK (material <> ''),
  fetched_at timestamptz NOT NULL
);

CREATE INDEX remote_keys_owner ON remote_keys (owner);
