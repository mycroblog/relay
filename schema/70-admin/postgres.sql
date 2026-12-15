-- SPDX-License-Identifier: AGPL-3.0-only
-- The administration module (ADR-0009): operators, their logins, sessions, API tokens, and the participants'
-- administrators' logins. Secrets are kept only as their SHA-256.

CREATE TABLE operators (
  id text PRIMARY KEY,
  name text NOT NULL,
  handle bytea NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE operator_passkeys (
  id bytea PRIMARY KEY,
  operator text NOT NULL REFERENCES operators (id) ON DELETE CASCADE,
  name text NOT NULL,
  data bytea NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  used_at timestamptz
);
CREATE INDEX operator_passkeys_operator ON operator_passkeys (operator);

CREATE TABLE operator_identities (
  issuer text NOT NULL,
  subject text NOT NULL,
  operator text NOT NULL REFERENCES operators (id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (issuer, subject)
);
CREATE INDEX operator_identities_operator ON operator_identities (operator);

CREATE TABLE operator_invitations (
  hash bytea PRIMARY KEY,
  kind text NOT NULL,
  name text NOT NULL,
  invited_by text NOT NULL,
  expires_at timestamptz NOT NULL
);

-- An operator's session or a participant's administrator's (ADR-0009 §1).
CREATE TABLE admin_sessions (
  hash bytea PRIMARY KEY,
  kind text NOT NULL,
  operator text REFERENCES operators (id) ON DELETE CASCADE,
  host text NOT NULL DEFAULT '',
  name text NOT NULL,
  expires_at timestamptz NOT NULL,
  idle_until timestamptz NOT NULL
);
CREATE INDEX admin_sessions_expires ON admin_sessions (expires_at);

CREATE TABLE api_tokens (
  id text PRIMARY KEY,
  hash bytea NOT NULL UNIQUE,
  name text NOT NULL,
  write boolean NOT NULL,
  operator text NOT NULL REFERENCES operators (id) ON DELETE CASCADE,
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  used_at timestamptz
);

-- What a login or registration through the browser needs at its end: used once.
CREATE TABLE admin_ceremonies (
  hash bytea PRIMARY KEY,
  data bytea NOT NULL,
  expires_at timestamptz NOT NULL
);

-- The relay's OAuth clients at the participants' servers.
CREATE TABLE admin_oauth_clients (
  host text NOT NULL,
  redirect text NOT NULL,
  client_id text NOT NULL,
  client_secret text NOT NULL,
  authorize_url text NOT NULL,
  token_url text NOT NULL,
  revoke_url text NOT NULL,
  scope text NOT NULL,
  pkce boolean NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (host, redirect)
);

-- The values to publish to prove a domain (ADR-0009 §4).
CREATE TABLE admin_domain_proofs (
  host text PRIMARY KEY,
  value text NOT NULL,
  expires_at timestamptz NOT NULL
);

-- The changes that someone asked for through the admin API (ADR-0009 §6). Only appended.
CREATE TABLE admin_changes (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  changed_at timestamptz NOT NULL DEFAULT now(),
  who_kind text NOT NULL,
  who_id text NOT NULL,
  who_name text NOT NULL,
  action text NOT NULL,
  target text NOT NULL,
  old_value text NOT NULL DEFAULT '',
  new_value text NOT NULL DEFAULT ''
);
CREATE INDEX admin_changes_at ON admin_changes (changed_at, id);
CREATE INDEX admin_changes_target ON admin_changes (target, changed_at, id);
