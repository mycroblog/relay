-- SPDX-License-Identifier: AGPL-3.0-only
-- The history of the posts' hashtags and languages (ADR-0008 §3, §4).

-- What a record left of a post. One row per record that carries or fetched a post.
CREATE TABLE attribute_entries (
  object text NOT NULL,
  record text NOT NULL,
  received_at timestamptz NOT NULL,
  known boolean NOT NULL,      -- false: the post could not be fetched
  tags text NOT NULL,          -- normalized, as a JSON array
  langs text NOT NULL,         -- normalized, as a JSON array
  expires_at timestamptz NOT NULL,
  PRIMARY KEY (object, record)
);
CREATE INDEX attribute_entries_expires ON attribute_entries (expires_at);

-- How far each partition of the log was filled, and who fills it.
CREATE TABLE attribute_fill (
  partition integer PRIMARY KEY,
  position bigint NOT NULL DEFAULT 0,
  generation bigint NOT NULL DEFAULT 0,
  leased_until timestamptz NOT NULL DEFAULT '-infinity'
);
