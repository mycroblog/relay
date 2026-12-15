-- SPDX-License-Identifier: AGPL-3.0-only
-- The participation module (ADR-0006).

-- How the relay takes new servers, and how its actor presents itself.
CREATE TABLE participation_settings (
  id smallint PRIMARY KEY CHECK (id = 1),
  join_mode text NOT NULL CHECK (join_mode IN ('approval', 'open')),
  display_name text NOT NULL DEFAULT '', -- empty: the host
  summary text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- The servers that joined, asked to, were refused, or left. A row of a server that left keeps the order of the
-- responses to it.
CREATE TABLE participants (
  host text PRIMARY KEY CHECK (host <> ''),
  actor text NOT NULL,
  inbox text NOT NULL,
  method text NOT NULL CHECK (method IN ('mastodon', 'litepub')),
  follow_id text NOT NULL,
  follow_activity bytea NOT NULL,
  approval text NOT NULL CHECK (approval IN ('pending', 'accepted', 'rejected', 'left')),
  delivery text NOT NULL CHECK (delivery IN ('', 'awaiting-accept', 'delivering', 'paused-operator', 'paused-automatic')),
  accept_delivered boolean NOT NULL,
  follow_back_id text NOT NULL DEFAULT '', -- empty: none
  follow_back_state text NOT NULL DEFAULT '',
  version bigint NOT NULL,
  software_name text NOT NULL DEFAULT '',
  software_version text NOT NULL DEFAULT '',
  software_checked_at timestamptz,
  delivering_since timestamptz, -- when the delivery first started; kept over pauses and a new Follow (ADR-0006 §4)
  condition text NOT NULL DEFAULT '', -- the participant's own condition (FR-232), as JSON; empty: none
  last_response_error text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CHECK ((approval = 'accepted') = (delivery <> ''))
);

CREATE INDEX participants_approval ON participants (approval, delivery);

-- The responses reserved with the changes that caused them (FR-106), sent in order per server.
CREATE TABLE participant_responses (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  host text NOT NULL REFERENCES participants (host),
  kind text NOT NULL CHECK (kind IN ('Accept', 'Reject', 'Follow', 'Undo')),
  version bigint NOT NULL,
  inbox text NOT NULL,
  body bytea NOT NULL,
  send_at timestamptz NOT NULL,
  attempts integer NOT NULL DEFAULT 0,
  lease_until timestamptz,
  lease_token text NOT NULL DEFAULT '',
  last_error text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX participant_responses_host ON participant_responses (host, id);
CREATE INDEX participant_responses_send_at ON participant_responses (send_at);

-- The blocked domains, with their subdomains (ADR-0006 §3).
CREATE TABLE domain_blocks (
  domain text PRIMARY KEY CHECK (domain <> ''),
  reason text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);

-- When a participant got or lost a condition of its own, and so moved to another group (ADR-0004 §1): the old group
-- delivers what was taken before, the new one what was taken after.
CREATE TABLE participant_moves (
  host text NOT NULL REFERENCES participants (host) ON DELETE CASCADE,
  moved_at timestamptz NOT NULL,
  conditioned boolean NOT NULL, -- whether it has a condition after the move
  PRIMARY KEY (host, moved_at)
);
CREATE INDEX participant_moves_moved_at ON participant_moves (moved_at);

-- The changes that someone asked for through the admin API, with who and the values before and after, written in
-- the transaction of the change (ADR-0009 §6). Only appended.
CREATE TABLE participation_changes (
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
CREATE INDEX participation_changes_at ON participation_changes (changed_at, id);
CREATE INDEX participation_changes_target ON participation_changes (target, changed_at, id);
