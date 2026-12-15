-- SPDX-License-Identifier: AGPL-3.0-only
-- The intake module (ADR-0011). Times are UTC text, as strftime('%Y-%m-%dT%H:%M:%fZ') writes them.

-- What the operator decides of the intake.
CREATE TABLE intake_settings (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  condition TEXT NOT NULL,          -- the relay's condition (FR-231), as JSON
  retention_seconds INTEGER NOT NULL CHECK (retention_seconds > 0), -- of the log (ADR-0002 §8)
  log_limit INTEGER NOT NULL CHECK (log_limit >= 0), -- bytes; 0: none (ADR-0011 §4)
  attribute_retention_seconds INTEGER NOT NULL DEFAULT 2592000 CHECK (attribute_retention_seconds > 0), -- of the history of posts (ADR-0008 §3)
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The activities being taken and taken, by the SHA-256 of their id (ADR-0011 §2). One row per activity.
CREATE TABLE intake_activities (
  key BLOB PRIMARY KEY,
  state TEXT NOT NULL CHECK (state IN ('holding', 'taken')),
  token TEXT NOT NULL, -- of the holder; empty once taken
  expires_at TEXT NOT NULL
) STRICT, WITHOUT ROWID;

CREATE INDEX intake_activities_expires ON intake_activities (expires_at);

-- The posts deleted and relayed, and the authors deleted, by the SHA-256 of their URI (ADR-0011 §2, §3). At most
-- one row per post or author and kind.
CREATE TABLE intake_marks (
  kind TEXT NOT NULL CHECK (kind IN ('deleted-post', 'deleted-author', 'relayed-post')),
  key BLOB NOT NULL,
  value TEXT NOT NULL DEFAULT '', -- of a relayed post: the id of its Create, when it was taken
  expires_at TEXT NOT NULL,
  PRIMARY KEY (kind, key)
) STRICT, WITHOUT ROWID;

CREATE INDEX intake_marks_expires ON intake_marks (expires_at);

-- The changes that someone asked for through the admin API, with who and the values before and after, written in
-- the transaction of the change (ADR-0009 §6). Only appended.
CREATE TABLE intake_changes (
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
CREATE INDEX intake_changes_at ON intake_changes (changed_at, id);
CREATE INDEX intake_changes_target ON intake_changes (target, changed_at, id);
