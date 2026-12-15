-- SPDX-License-Identifier: AGPL-3.0-only
-- The administration module (ADR-0009): operators, their logins, sessions, API tokens, and the participants'
-- administrators' logins. Secrets are kept only as their SHA-256.

CREATE TABLE operators (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  handle BLOB NOT NULL UNIQUE,
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE TABLE operator_passkeys (
  id BLOB PRIMARY KEY,
  operator TEXT NOT NULL REFERENCES operators (id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  data BLOB NOT NULL,
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  used_at TEXT
) STRICT;
CREATE INDEX operator_passkeys_operator ON operator_passkeys (operator);

CREATE TABLE operator_identities (
  issuer TEXT NOT NULL,
  subject TEXT NOT NULL,
  operator TEXT NOT NULL REFERENCES operators (id) ON DELETE CASCADE,
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  PRIMARY KEY (issuer, subject)
) STRICT;
CREATE INDEX operator_identities_operator ON operator_identities (operator);

CREATE TABLE operator_invitations (
  hash BLOB PRIMARY KEY,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  invited_by TEXT NOT NULL,
  expires_at TEXT NOT NULL
) STRICT;

-- An operator's session or a participant's administrator's (ADR-0009 §1).
CREATE TABLE admin_sessions (
  hash BLOB PRIMARY KEY,
  kind TEXT NOT NULL,
  operator TEXT REFERENCES operators (id) ON DELETE CASCADE,
  host TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  idle_until TEXT NOT NULL
) STRICT;
CREATE INDEX admin_sessions_expires ON admin_sessions (expires_at);

CREATE TABLE api_tokens (
  id TEXT PRIMARY KEY,
  hash BLOB NOT NULL UNIQUE,
  name TEXT NOT NULL,
  write INTEGER NOT NULL,
  operator TEXT NOT NULL REFERENCES operators (id) ON DELETE CASCADE,
  expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  used_at TEXT
) STRICT;

-- What a login or registration through the browser needs at its end: used once.
CREATE TABLE admin_ceremonies (
  hash BLOB PRIMARY KEY,
  data BLOB NOT NULL,
  expires_at TEXT NOT NULL
) STRICT;

-- The relay's OAuth clients at the participants' servers.
CREATE TABLE admin_oauth_clients (
  host TEXT NOT NULL,
  redirect TEXT NOT NULL,
  client_id TEXT NOT NULL,
  client_secret TEXT NOT NULL,
  authorize_url TEXT NOT NULL,
  token_url TEXT NOT NULL,
  revoke_url TEXT NOT NULL,
  scope TEXT NOT NULL,
  pkce INTEGER NOT NULL,
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  PRIMARY KEY (host, redirect)
) STRICT;

-- The values to publish to prove a domain (ADR-0009 §4).
CREATE TABLE admin_domain_proofs (
  host TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  expires_at TEXT NOT NULL
) STRICT;

-- The changes that someone asked for through the admin API (ADR-0009 §6). Only appended.
CREATE TABLE admin_changes (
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
CREATE INDEX admin_changes_at ON admin_changes (changed_at, id);
CREATE INDEX admin_changes_target ON admin_changes (target, changed_at, id);
