-- SPDX-License-Identifier: AGPL-3.0-only
-- The participation module (ADR-0006). Times are RFC 3339 text in UTC.

-- How the relay takes new servers, and how its actor presents itself.
CREATE TABLE participation_settings (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  join_mode TEXT NOT NULL CHECK (join_mode IN ('approval', 'open')),
  display_name TEXT NOT NULL DEFAULT '', -- empty: the host
  summary TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The servers that joined, asked to, were refused, or left. A row of a server that left keeps the order of the
-- responses to it.
CREATE TABLE participants (
  host TEXT PRIMARY KEY CHECK (host <> ''),
  actor TEXT NOT NULL,
  inbox TEXT NOT NULL,
  method TEXT NOT NULL CHECK (method IN ('mastodon', 'litepub')),
  follow_id TEXT NOT NULL,
  follow_activity BLOB NOT NULL,
  approval TEXT NOT NULL CHECK (approval IN ('pending', 'accepted', 'rejected', 'left')),
  delivery TEXT NOT NULL CHECK (delivery IN ('', 'awaiting-accept', 'delivering', 'paused-operator', 'paused-automatic')),
  accept_delivered INTEGER NOT NULL CHECK (accept_delivered IN (0, 1)),
  follow_back_id TEXT NOT NULL DEFAULT '', -- empty: none
  follow_back_state TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL,
  software_name TEXT NOT NULL DEFAULT '',
  software_version TEXT NOT NULL DEFAULT '',
  software_checked_at TEXT,
  delivering_since TEXT, -- when the delivery first started; kept over pauses and a new Follow (ADR-0006 §4)
  condition TEXT NOT NULL DEFAULT '', -- the participant's own condition (FR-232), as JSON; empty: none
  last_response_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  CHECK ((approval = 'accepted') = (delivery <> ''))
) STRICT;

CREATE INDEX participants_approval ON participants (approval, delivery);

-- The responses reserved with the changes that caused them (FR-106), sent in order per server.
CREATE TABLE participant_responses (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  host TEXT NOT NULL REFERENCES participants (host),
  kind TEXT NOT NULL CHECK (kind IN ('Accept', 'Reject', 'Follow', 'Undo')),
  version INTEGER NOT NULL,
  inbox TEXT NOT NULL,
  body BLOB NOT NULL,
  send_at TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  lease_until TEXT,
  lease_token TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE INDEX participant_responses_host ON participant_responses (host, id);
CREATE INDEX participant_responses_send_at ON participant_responses (send_at);

-- The blocked domains, with their subdomains (ADR-0006 §3).
CREATE TABLE domain_blocks (
  domain TEXT PRIMARY KEY CHECK (domain <> ''),
  reason TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- When a participant got or lost a condition of its own, and so moved to another group (ADR-0004 §1): the old group
-- delivers what was taken before, the new one what was taken after.
CREATE TABLE participant_moves (
  host TEXT NOT NULL REFERENCES participants (host) ON DELETE CASCADE,
  moved_at TEXT NOT NULL,
  conditioned INTEGER NOT NULL, -- whether it has a condition after the move
  PRIMARY KEY (host, moved_at)
) STRICT;
CREATE INDEX participant_moves_moved_at ON participant_moves (moved_at);

-- The changes that someone asked for through the admin API, with who and the values before and after, written in
-- the transaction of the change (ADR-0009 §6). Only appended.
CREATE TABLE participation_changes (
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
CREATE INDEX participation_changes_at ON participation_changes (changed_at, id);
CREATE INDEX participation_changes_target ON participation_changes (target, changed_at, id);
