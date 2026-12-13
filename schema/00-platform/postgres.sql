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
