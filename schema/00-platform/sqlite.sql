-- SPDX-License-Identifier: AGPL-3.0-only
-- What the process checks when it starts (ADR-0003 §4, ADR-0013 §3). Times are RFC 3339 text in UTC.

-- The version of the schema that `relay schema apply` last brought the database to.
CREATE TABLE schema_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  version INTEGER NOT NULL CHECK (version > 0),
  applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The public host name that the relay first started with. It is part of the actor's URI.
CREATE TABLE instance (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  host TEXT NOT NULL CHECK (host <> ''),
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The identity of the log that the positions are of (ADR-0002 §9): another log numbers its records differently.
CREATE TABLE log_identity (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  identity TEXT NOT NULL CHECK (identity <> '')
) STRICT;

-- The processes that run in each role, as far as they told of late: they divide the limits that they share
-- (ADR-0004 §3).
CREATE TABLE processes (
  role TEXT NOT NULL,
  id TEXT NOT NULL,
  seen_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
  PRIMARY KEY (role, id)
) STRICT;
