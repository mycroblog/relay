-- SPDX-License-Identifier: AGPL-3.0-only
-- The delivery module (ADR-0004).

-- What the operator decides of the delivery: the width of the leases, in partitions.
CREATE TABLE delivery_settings (
  id smallint PRIMARY KEY CHECK (id = 1),
  width integer NOT NULL CHECK (width >= 1),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- The leases: a range of partitions of a width, for a group (ADR-0004 §2). The generation changes with every holder;
-- what a holder writes is kept only while its generation is there and the lease has not run out.
CREATE TABLE delivery_leases (
  grp integer NOT NULL,
  width integer NOT NULL,
  rng integer NOT NULL,
  generation bigint NOT NULL,
  expires_at timestamptz NOT NULL,
  PRIMARY KEY (grp, width, rng)
);

-- The groups' positions: the last record of the partition that the group is done with.
CREATE TABLE delivery_positions (
  grp integer NOT NULL,
  partition integer NOT NULL,
  position bigint NOT NULL,
  PRIMARY KEY (grp, partition)
);

-- The participants out of their groups, with their own positions (ADR-0004 §4).
CREATE TABLE delivery_detached (
  host text NOT NULL,
  partition integer NOT NULL,
  position bigint NOT NULL,
  PRIMARY KEY (host, partition)
);

-- Where each member of a group has joined it: by partition, with the start of its delivery that the join was for. A
-- lease that meets a member without one finds where it starts, so that a cache of the participants that is late
-- loses nothing (ADR-0001 §6, behavior.md §6).
CREATE TABLE delivery_joined (
  host text NOT NULL,
  partition integer NOT NULL,
  since timestamptz NOT NULL,
  PRIMARY KEY (host, partition)
);

-- The records after a detached participant's position that it has already (ADR-0004 §5).
CREATE TABLE delivery_exceptions (
  host text NOT NULL,
  partition integer NOT NULL,
  position bigint NOT NULL,
  PRIMARY KEY (host, partition, position)
);

-- The records that a participant failed on as if it was not well (ADR-0004 §5): each is counted on its own, for the
-- leases try different ones. Gone once the participant's position is past it.
CREATE TABLE delivery_failing (
  host text NOT NULL,
  partition integer NOT NULL,
  position bigint NOT NULL,
  tries integer NOT NULL DEFAULT 1,
  others_through boolean NOT NULL DEFAULT false, -- others went through since it first failed
  next_try_at timestamptz, -- when others go through: when to try it again
  PRIMARY KEY (host, partition, position)
);

-- How the participants fare, shared by every partition (ADR-0004 §4, §5). A row for those that failed of late.
CREATE TABLE delivery_receivers (
  host text PRIMARY KEY,
  failures integer NOT NULL DEFAULT 0,    -- in a row; 0: well
  next_try_at timestamptz,                -- while not well: when to try again
  probing_until timestamptz,              -- a process is trying it
  reason text NOT NULL DEFAULT '',        -- of the last failure
  refusals integer NOT NULL DEFAULT 0,    -- new posts refused in a row
  last_taken_at timestamptz,              -- when it last took a record, to the minute; for the operator
  last_failed_at timestamptz,             -- when it was last not well, and why; kept after it recovers
  last_failure text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- The timed reservations (ADR-0004 §7).
CREATE TABLE delivery_reservations (
  host text NOT NULL,
  partition integer NOT NULL,
  position bigint NOT NULL,
  form text NOT NULL,
  send_at timestamptz NOT NULL,
  token text NOT NULL DEFAULT '',  -- of the holder while one sends it
  PRIMARY KEY (host, partition, position)
);
CREATE INDEX delivery_reservations_send_at ON delivery_reservations (send_at);

-- The deliveries given up, counted by participant and reason (ADR-0004 §5).
CREATE TABLE delivery_given_up (
  host text NOT NULL,
  reason text NOT NULL,
  total bigint NOT NULL,
  PRIMARY KEY (host, reason)
);

-- The last deliveries given up of each participant, with the record and the answer.
CREATE TABLE delivery_given_up_recent (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  host text NOT NULL,
  reason text NOT NULL,
  record_id text NOT NULL,
  activity text NOT NULL,
  response text NOT NULL,
  given_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX delivery_given_up_recent_host ON delivery_given_up_recent (host, id);

-- The changes that someone asked for through the admin API, with who and the values before and after, written in
-- the transaction of the change (ADR-0009 §6). Only appended.
CREATE TABLE delivery_changes (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  changed_at timestamptz NOT NULL DEFAULT now(),
  who_kind text NOT NULL,
  who_id text NOT NULL,
  who_name text NOT NULL,
  action text NOT NULL,
  target text NOT NULL,
  old_value text NOT NULL DEFAULT '',
  new_value text NOT NULL DEFAULT ''
);
CREATE INDEX delivery_changes_at ON delivery_changes (changed_at, id);
CREATE INDEX delivery_changes_target ON delivery_changes (target, changed_at, id);
