-- SPDX-License-Identifier: AGPL-3.0-only
-- The history of the posts' hashtags and languages (ADR-0008 §3, §4). Times are UTC text, as
-- strftime('%Y-%m-%dT%H:%M:%fZ') writes them.

-- What a record left of a post. One row per record that carries or fetched a post.
CREATE TABLE attribute_entries (
  object TEXT NOT NULL,
  record TEXT NOT NULL,
  received_at TEXT NOT NULL,
  known INTEGER NOT NULL,      -- 0: the post could not be fetched
  tags TEXT NOT NULL,          -- normalized, as a JSON array
  langs TEXT NOT NULL,         -- normalized, as a JSON array
  expires_at TEXT NOT NULL,
  PRIMARY KEY (object, record)
) STRICT;
CREATE INDEX attribute_entries_expires ON attribute_entries (expires_at);

-- How far each partition of the log was filled, and who fills it.
CREATE TABLE attribute_fill (
  partition INTEGER PRIMARY KEY,
  position INTEGER NOT NULL DEFAULT 0,
  generation INTEGER NOT NULL DEFAULT 0,
  leased_until TEXT NOT NULL DEFAULT ''
) STRICT;
