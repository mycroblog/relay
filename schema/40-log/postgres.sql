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
