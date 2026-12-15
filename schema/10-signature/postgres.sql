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

-- The form of HTTP signature that each host took last; draft-cavage until a host refuses it (ADR-0005 §3).
CREATE TABLE peer_schemes (
  host text PRIMARY KEY CHECK (host <> ''),
  scheme text NOT NULL CHECK (scheme IN ('draft-cavage', 'rfc9421')),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- The relay's own key: the one in use when it last started, and the one it changes from while a change goes on
-- (ADR-0005 §5).
CREATE TABLE relay_key_state (
  id smallint PRIMARY KEY CHECK (id = 1),
  current_key_id text NOT NULL,
  previous_key_id text NOT NULL DEFAULT '', -- empty: no change goes on
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- The participants still on the old key while the relay changes keys.
CREATE TABLE relay_key_switches (
  host text PRIMARY KEY,
  inbox text NOT NULL,
  sent boolean NOT NULL DEFAULT false, -- the Update with the new key reached it
  next_at timestamptz NOT NULL DEFAULT now(), -- when to send the Update, or to switch once it was sent
  attempts integer NOT NULL DEFAULT 0,
  reason text NOT NULL DEFAULT ''
);

-- The changes that someone asked for through the admin API, with who and the values before and after, written in
-- the transaction of the change (ADR-0009 §6). Only appended.
CREATE TABLE signature_changes (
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
CREATE INDEX signature_changes_at ON signature_changes (changed_at, id);
CREATE INDEX signature_changes_target ON signature_changes (target, changed_at, id);
