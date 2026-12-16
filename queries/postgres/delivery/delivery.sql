-- SPDX-License-Identifier: AGPL-3.0-only

-- name: Width :many
SELECT width FROM delivery_settings WHERE id = 1;

-- name: PutWidth :exec
INSERT INTO delivery_settings (id, width) VALUES (1, @width)
ON CONFLICT (id) DO UPDATE SET width = excluded.width, updated_at = now();

-- name: LockLeases :exec
-- Takes the leases one at a time, so that two of different widths are never given at once.
SELECT pg_advisory_xact_lock(7243005);

-- name: OtherWidthLeased :one
SELECT count(*) FROM delivery_leases WHERE width <> @width AND expires_at > now();

-- name: AcquireLease :many
INSERT INTO delivery_leases (grp, width, rng, generation, expires_at)
VALUES (@grp, @width, @rng, 1, now() + make_interval(secs => @hold_seconds::float8))
ON CONFLICT (grp, width, rng) DO UPDATE SET generation = delivery_leases.generation + 1, expires_at = excluded.expires_at
WHERE delivery_leases.expires_at <= now()
RETURNING generation, EXTRACT(EPOCH FROM expires_at - now())::float8 AS remaining;

-- name: RenewLease :many
-- Extends a lease that is still held by the caller: the fence of every write of its delivery (ADR-0004 §2).
UPDATE delivery_leases SET expires_at = now() + make_interval(secs => @hold_seconds::float8)
WHERE grp = @grp AND width = @width AND rng = @rng AND generation = @generation AND expires_at > now()
RETURNING EXTRACT(EPOCH FROM expires_at - now())::float8 AS remaining;

-- name: ReleaseLease :exec
UPDATE delivery_leases SET expires_at = now()
WHERE grp = @grp AND width = @width AND rng = @rng AND generation = @generation AND expires_at > now();

-- name: LiveLeases :many
SELECT grp, rng FROM delivery_leases WHERE width = @width AND expires_at > now();

-- name: GroupPositions :many
SELECT partition, position FROM delivery_positions WHERE grp = @grp AND partition BETWEEN @first AND @last;

-- name: AllPositions :many
SELECT grp, partition, position FROM delivery_positions;

-- name: SetPosition :exec
INSERT INTO delivery_positions (grp, partition, position) VALUES (@grp, @partition, @position)
ON CONFLICT (grp, partition) DO UPDATE SET position = excluded.position;

-- name: DetachedIn :many
SELECT host, partition, position FROM delivery_detached WHERE partition BETWEEN @first AND @last;

-- name: AllDetached :many
SELECT host, partition, position FROM delivery_detached;

-- name: JoinedIn :many
SELECT host, partition, since FROM delivery_joined WHERE partition BETWEEN @first AND @last;

-- name: SetJoined :exec
INSERT INTO delivery_joined (host, partition, since) VALUES (@host, @partition, @since)
ON CONFLICT (host, partition) DO UPDATE SET since = excluded.since;

-- name: ForgetJoined :exec
DELETE FROM delivery_joined WHERE host = @host;

-- name: ExceptionsIn :many
SELECT host, partition, position FROM delivery_exceptions WHERE partition BETWEEN @first AND @last;

-- name: SetDetached :exec
INSERT INTO delivery_detached (host, partition, position) VALUES (@host, @partition, @position)
ON CONFLICT (host, partition) DO UPDATE SET position = excluded.position;

-- name: FallDetached :exec
INSERT INTO delivery_detached (host, partition, position) VALUES (@host, @partition, @position)
ON CONFLICT (host, partition) DO UPDATE SET position = LEAST(delivery_detached.position, excluded.position);

-- name: DropDetached :exec
DELETE FROM delivery_detached WHERE host = @host AND partition = @partition;

-- name: AddException :exec
INSERT INTO delivery_exceptions (host, partition, position) VALUES (@host, @partition, @position) ON CONFLICT DO NOTHING;

-- name: DropExceptions :exec
-- Drops the exceptions of a partition up to a position.
DELETE FROM delivery_exceptions WHERE host = @host AND partition = @partition AND position <= @position;

-- name: Health :many
-- The participants that are not well.
SELECT host, failures, reason,
  coalesce(EXTRACT(EPOCH FROM next_try_at - now()), 0)::float8 AS wait
FROM delivery_receivers WHERE failures > 0;

-- name: Failing :many
SELECT host, partition, position, tries, others_through,
  coalesce(EXTRACT(EPOCH FROM next_try_at - now()), 0)::float8 AS wait
FROM delivery_failing;

-- name: CountFailing :exec
INSERT INTO delivery_failing (host, partition, position) VALUES (@host, @partition, @position)
ON CONFLICT (host, partition, position) DO UPDATE SET tries = delivery_failing.tries + 1;

-- name: CountFailingAlone :one
-- The record failed while others went through.
INSERT INTO delivery_failing (host, partition, position, others_through) VALUES (@host, @partition, @position, true)
ON CONFLICT (host, partition, position) DO UPDATE SET tries = delivery_failing.tries + 1, others_through = excluded.others_through
RETURNING tries;

-- name: PutOffFailing :exec
UPDATE delivery_failing SET next_try_at = now() + make_interval(secs => @wait_seconds::float8)
WHERE host = @host AND partition = @partition AND position = @position;

-- name: OthersThrough :exec
-- The participant is well again: if a record fails again after this, it is the record that fails.
UPDATE delivery_failing SET others_through = true WHERE host = @host;

-- name: DropFailing :exec
-- Drops the failing records of a partition up to a position.
DELETE FROM delivery_failing WHERE host = @host AND partition = @partition AND position <= @position;

-- name: ForgetFailing :exec
DELETE FROM delivery_failing WHERE host = @host;

-- name: MarkUnwell :one
-- Counts a failure, unless one was counted already and its next try has not come.
INSERT INTO delivery_receivers (host, failures, reason, last_failed_at, last_failure)
VALUES (@host, 1, @reason, now(), @reason)
ON CONFLICT (host) DO UPDATE SET
  failures = CASE WHEN delivery_receivers.failures > 0 AND delivery_receivers.next_try_at > now()
    THEN delivery_receivers.failures ELSE delivery_receivers.failures + 1 END,
  reason = excluded.reason,
  probing_until = NULL, updated_at = now(),
  last_failed_at = excluded.last_failed_at, last_failure = excluded.last_failure
RETURNING failures;

-- name: SetNextTry :one
UPDATE delivery_receivers
SET next_try_at = GREATEST(coalesce(next_try_at, now()), now() + make_interval(secs => @wait_seconds::float8))
WHERE host = @host
RETURNING EXTRACT(EPOCH FROM next_try_at - now())::float8 AS wait;

-- name: ClaimProbe :many
UPDATE delivery_receivers SET probing_until = now() + make_interval(secs => @hold_seconds::float8)
WHERE host = @host AND failures > 0 AND next_try_at <= now() AND (probing_until IS NULL OR probing_until <= now())
RETURNING host;

-- name: Recover :exec
UPDATE delivery_receivers SET failures = 0, next_try_at = NULL, probing_until = NULL, reason = '',
  updated_at = now()
WHERE host = @host;

-- name: Took :exec
-- The participants took a record: for the operator, not for the delivery. In one order, so that two processes do not
-- wait for each other.
INSERT INTO delivery_receivers (host, last_taken_at) SELECT DISTINCT host, now() FROM unnest(@hosts::text[]) AS host ORDER BY host
ON CONFLICT (host) DO UPDATE SET last_taken_at = excluded.last_taken_at;

-- name: LastTries :many
SELECT last_taken_at, last_failed_at, last_failure FROM delivery_receivers WHERE host = @host;

-- name: TallyTaken :one
-- A new post went through: the refusals in a row are those after it.
INSERT INTO delivery_receivers (host, refusals) VALUES (@host, @refused)
ON CONFLICT (host) DO UPDATE SET refusals = excluded.refusals, updated_at = now()
RETURNING refusals;

-- name: TallyRefused :one
INSERT INTO delivery_receivers (host, refusals) VALUES (@host, @refused)
ON CONFLICT (host) DO UPDATE SET refusals = delivery_receivers.refusals + excluded.refusals, updated_at = now()
RETURNING refusals;

-- name: Reserve :exec
INSERT INTO delivery_reservations (host, partition, position, form, send_at)
VALUES (@host, @partition, @position, @form, @send_at) ON CONFLICT DO NOTHING;

-- name: DueReservations :many
-- Claims the reservations whose time has come by putting them off for the hold: a holder that vanishes leaves them
-- to be sent then.
UPDATE delivery_reservations SET token = @token, send_at = now() + make_interval(secs => @hold_seconds::float8)
WHERE (host, partition, position) IN (
  SELECT r.host, r.partition, r.position FROM delivery_reservations r
  WHERE r.send_at <= now() AND NOT EXISTS (
    SELECT 1 FROM delivery_receivers h WHERE h.host = r.host AND h.failures > 0 AND h.next_try_at > now())
  ORDER BY r.send_at LIMIT @max FOR UPDATE SKIP LOCKED)
RETURNING host, partition, position, form;

-- name: FinishReservation :exec
DELETE FROM delivery_reservations WHERE host = @host AND partition = @partition AND position = @position AND token = @token;

-- name: PostponeReservation :exec
UPDATE delivery_reservations SET send_at = now() + make_interval(secs => @wait_seconds::float8), token = ''
WHERE host = @host AND partition = @partition AND position = @position AND token = @token;

-- name: KnownHosts :many
-- The participants that the delivery keeps something of.
SELECT host FROM delivery_detached UNION SELECT host FROM delivery_joined UNION SELECT host FROM delivery_receivers
UNION SELECT host FROM delivery_reservations UNION SELECT host FROM delivery_given_up;

-- name: CountGivenUp :exec
INSERT INTO delivery_given_up (host, reason, total) VALUES (@host, @reason, @total)
ON CONFLICT (host, reason) DO UPDATE SET total = delivery_given_up.total + excluded.total;

-- name: AddRecentGivenUp :exec
INSERT INTO delivery_given_up_recent (host, reason, record_id, activity, response)
VALUES (@host, @reason, @record_id, @activity, @response);

-- name: RecentCutoff :many
-- The newest delivery of a participant given up that is past those kept.
SELECT id FROM delivery_given_up_recent WHERE host = @host ORDER BY id DESC LIMIT 1 OFFSET @keep;

-- name: TrimRecentGivenUp :exec
DELETE FROM delivery_given_up_recent WHERE host = @host AND id <= @id;

-- name: GivenUpCounts :many
SELECT reason, total FROM delivery_given_up WHERE host = @host;

-- name: RecentGivenUp :many
SELECT reason, record_id, activity, response, given_at FROM delivery_given_up_recent WHERE host = @host ORDER BY id DESC;

-- name: GroupFloors :many
SELECT partition, min(position)::bigint AS position, count(*) AS members FROM delivery_positions GROUP BY partition;

-- name: DetachedFloors :many
SELECT partition, min(position)::bigint AS position FROM delivery_detached GROUP BY partition;

-- name: ReservationFloors :many
SELECT partition, (min(position) - 1)::bigint AS position FROM delivery_reservations GROUP BY partition;

-- name: ForgetDetached :exec
DELETE FROM delivery_detached WHERE host = @host;

-- name: ForgetExceptions :exec
DELETE FROM delivery_exceptions WHERE host = @host;

-- name: ForgetReceiver :exec
DELETE FROM delivery_receivers WHERE host = @host;

-- name: ForgetReservations :exec
DELETE FROM delivery_reservations WHERE host = @host;

-- name: ForgetGivenUp :exec
DELETE FROM delivery_given_up WHERE host = @host;

-- name: ForgetRecentGivenUp :exec
DELETE FROM delivery_given_up_recent WHERE host = @host;

-- name: Refusing :many
SELECT host, refusals FROM delivery_receivers WHERE refusals > 0;
