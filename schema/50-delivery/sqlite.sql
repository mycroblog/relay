-- SPDX-License-Identifier: AGPL-3.0-only
-- The delivery module (ADR-0004).

-- What the operator decides of the delivery: the width of the leases, in partitions.
CREATE TABLE delivery_settings (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  width INTEGER NOT NULL CHECK (width >= 1),
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The leases: a range of partitions of a width, for a group (ADR-0004 §2). The generation changes with every holder;
-- what a holder writes is kept only while its generation is there and the lease has not run out.
CREATE TABLE delivery_leases (
  grp INTEGER NOT NULL,
  width INTEGER NOT NULL,
  rng INTEGER NOT NULL,
  generation INTEGER NOT NULL,
  expires_at TEXT NOT NULL,
  PRIMARY KEY (grp, width, rng)
) STRICT;

-- The groups' positions: the last record of the partition that the group is done with.
CREATE TABLE delivery_positions (
  grp INTEGER NOT NULL,
  partition INTEGER NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY (grp, partition)
) STRICT, WITHOUT ROWID;

-- The participants out of their groups, with their own positions (ADR-0004 §4).
CREATE TABLE delivery_detached (
  host TEXT NOT NULL,
  partition INTEGER NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY (host, partition)
) STRICT, WITHOUT ROWID;

-- Where each member of a group has joined it: by partition, with the start of its delivery that the join was for. A
-- lease that meets a member without one finds where it starts, so that a cache of the participants that is late
-- loses nothing (ADR-0001 §6, behavior.md §6).
CREATE TABLE delivery_joined (
  host TEXT NOT NULL,
  partition INTEGER NOT NULL,
  since TEXT NOT NULL,
  PRIMARY KEY (host, partition)
) STRICT, WITHOUT ROWID;

-- The records after a detached participant's position that it has already (ADR-0004 §5).
CREATE TABLE delivery_exceptions (
  host TEXT NOT NULL,
  partition INTEGER NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY (host, partition, position)
) STRICT, WITHOUT ROWID;

-- The records that a participant failed on as if it was not well (ADR-0004 §5): each is counted on its own, for the
-- leases try different ones. Gone once the participant's position is past it.
CREATE TABLE delivery_failing (
  host TEXT NOT NULL,
  partition INTEGER NOT NULL,
  position INTEGER NOT NULL,
  tries INTEGER NOT NULL DEFAULT 1,
  others_through INTEGER NOT NULL DEFAULT 0, -- others went through since it first failed
  next_try_at TEXT, -- when others go through: when to try it again
  PRIMARY KEY (host, partition, position)
) STRICT, WITHOUT ROWID;

-- How the participants fare, shared by every partition (ADR-0004 §4, §5). A row for those that failed of late.
CREATE TABLE delivery_receivers (
  host TEXT PRIMARY KEY,
  failures INTEGER NOT NULL DEFAULT 0,    -- in a row; 0: well
  next_try_at TEXT,                       -- while not well: when to try again
  probing_until TEXT,                     -- a process is trying it
  reason TEXT NOT NULL DEFAULT '',        -- of the last failure
  refusals INTEGER NOT NULL DEFAULT 0,    -- new posts refused in a row
  last_taken_at TEXT,                     -- when it last took a record, to the minute; for the operator
  last_failed_at TEXT,                    -- when it was last not well, and why; kept after it recovers
  last_failure TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The timed reservations (ADR-0004 §7).
CREATE TABLE delivery_reservations (
  host TEXT NOT NULL,
  partition INTEGER NOT NULL,
  position INTEGER NOT NULL,
  form TEXT NOT NULL,
  send_at TEXT NOT NULL,
  token TEXT NOT NULL DEFAULT '',  -- of the holder while one sends it
  PRIMARY KEY (host, partition, position)
) STRICT;
CREATE INDEX delivery_reservations_send_at ON delivery_reservations (send_at);

-- The deliveries given up, counted by participant and reason (ADR-0004 §5).
CREATE TABLE delivery_given_up (
  host TEXT NOT NULL,
  reason TEXT NOT NULL,
  total INTEGER NOT NULL,
  PRIMARY KEY (host, reason)
) STRICT;

-- The last deliveries given up of each participant, with the record and the answer.
CREATE TABLE delivery_given_up_recent (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  host TEXT NOT NULL,
  reason TEXT NOT NULL,
  record_id TEXT NOT NULL,
  activity TEXT NOT NULL,
  response TEXT NOT NULL,
  given_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;
CREATE INDEX delivery_given_up_recent_host ON delivery_given_up_recent (host, id);

-- The changes that someone asked for through the admin API, with who and the values before and after, written in
-- the transaction of the change (ADR-0009 §6). Only appended.
CREATE TABLE delivery_changes (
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
CREATE INDEX delivery_changes_at ON delivery_changes (changed_at, id);
CREATE INDEX delivery_changes_target ON delivery_changes (target, changed_at, id);
