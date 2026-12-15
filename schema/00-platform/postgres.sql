-- SPDX-License-Identifier: AGPL-3.0-only
-- What the process checks when it starts (ADR-0003 §4, ADR-0013 §3).

-- The version of the schema that `relay schema apply` last brought the database to.
CREATE TABLE schema_state (
  id smallint PRIMARY KEY CHECK (id = 1),
  version integer NOT NULL CHECK (version > 0),
  applied_at timestamptz NOT NULL DEFAULT now()
);

-- The public host name that the relay first started with. It is part of the actor's URI.
CREATE TABLE instance (
  id smallint PRIMARY KEY CHECK (id = 1),
  host text NOT NULL CHECK (host <> ''),
  created_at timestamptz NOT NULL DEFAULT now()
);

-- The identity of the log that the positions are of (ADR-0002 §9): another log numbers its records differently.
CREATE TABLE log_identity (
  id smallint PRIMARY KEY CHECK (id = 1),
  identity text NOT NULL CHECK (identity <> '')
);

-- The processes that run in each role, as far as they told of late: they divide the limits that they share
-- (ADR-0004 §3).
CREATE TABLE processes (
  role text NOT NULL,
  id text NOT NULL,
  seen_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (role, id)
);
