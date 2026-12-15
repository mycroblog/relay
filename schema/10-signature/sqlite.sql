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

-- The relay's own key: the one in use when it last started, and the one it changes from while a change goes on
-- (ADR-0005 §5).
CREATE TABLE relay_key_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  current_key_id TEXT NOT NULL,
  previous_key_id TEXT NOT NULL DEFAULT '', -- empty: no change goes on
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The participants still on the old key while the relay changes keys.
CREATE TABLE relay_key_switches (
  host TEXT PRIMARY KEY,
  inbox TEXT NOT NULL,
  sent INTEGER NOT NULL DEFAULT 0, -- the Update with the new key reached it
  next_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')), -- when to send the Update, or to switch once it was sent
  attempts INTEGER NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT ''
) STRICT;

-- The changes that someone asked for through the admin API, with who and the values before and after, written in
-- the transaction of the change (ADR-0009 §6). Only appended.
CREATE TABLE signature_changes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  changed_at TEXT NOT NULL,
  who_kind TEXT NOT NULL,
  who_id TEXT NOT NULL,
  who_name TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL,
  old_value TEXT NOT NULL DEFAULT '',
  new_value TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX signature_changes_at ON signature_changes (changed_at, id);
CREATE INDEX signature_changes_target ON signature_changes (target, changed_at, id);
