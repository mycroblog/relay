-- SPDX-License-Identifier: AGPL-3.0-only
-- The log in the database (ADR-0002 §4). Writes per post: one record, and one update of its partition.

-- The partitions: the last position given, and the size of the records held. SQLite has one writer at a time, so
-- positions commit in order (ADR-0002 §1.2).
CREATE TABLE log_partitions (
  partition INTEGER PRIMARY KEY CHECK (partition >= 0),
  last_position INTEGER NOT NULL,
  bytes INTEGER NOT NULL
) STRICT;

-- The records (project/architecture/behavior.md §1).
CREATE TABLE log_records (
  partition INTEGER NOT NULL,
  position INTEGER NOT NULL,
  id TEXT NOT NULL,
  kind TEXT NOT NULL,
  activity TEXT NOT NULL,
  actor TEXT NOT NULL,
  object TEXT NOT NULL,
  sender TEXT NOT NULL,
  visibility TEXT NOT NULL,
  create_activity TEXT NOT NULL DEFAULT '',
  relayed INTEGER NOT NULL,
  ld_signature TEXT NOT NULL,
  proof TEXT NOT NULL,
  body BLOB NOT NULL,
  size INTEGER NOT NULL,
  received_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  PRIMARY KEY (partition, position)
) STRICT, WITHOUT ROWID;
