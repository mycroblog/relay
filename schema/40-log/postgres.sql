-- SPDX-License-Identifier: AGPL-3.0-only
-- The log in the database (ADR-0002 §4). Writes per post: one record, and one update of its partition.

-- The partitions: the last position given, and the size of the records held. Appends to a partition hold its
-- row until they commit, so that positions commit in order (ADR-0002 §1.2).
CREATE TABLE log_partitions (
  partition integer PRIMARY KEY CHECK (partition >= 0),
  last_position bigint NOT NULL,
  bytes bigint NOT NULL
);

-- The records (project/architecture/behavior.md §1).
CREATE TABLE log_records (
  partition integer NOT NULL,
  position bigint NOT NULL,
  id uuid NOT NULL,
  kind text NOT NULL,
  activity text NOT NULL,
  actor text NOT NULL,
  object text NOT NULL,
  sender text NOT NULL,
  visibility text NOT NULL,
  create_activity text NOT NULL DEFAULT '',
  relayed boolean NOT NULL,
  ld_signature text NOT NULL,
  proof text NOT NULL,
  body bytea NOT NULL,
  size bigint NOT NULL,
  received_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (partition, position)
);

-- The records that came through an inlet (ADR-0002 §6), so that one that the broker gives twice is appended once.
-- With an inlet only: one row per post, for a day.
CREATE TABLE log_ingested (
  id uuid PRIMARY KEY,
  at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX log_ingested_at ON log_ingested (at);

-- The records too large for a message of the inlet: the message only names them.
CREATE TABLE log_spilled (
  id uuid PRIMARY KEY,
  data bytea NOT NULL,
  at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX log_spilled_at ON log_spilled (at);
