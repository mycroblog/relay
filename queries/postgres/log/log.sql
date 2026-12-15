-- SPDX-License-Identifier: AGPL-3.0-only

-- name: AdvancePartition :one
-- Gives count positions in the partition, and holds its row until the transaction ends.
INSERT INTO log_partitions (partition, last_position, bytes) VALUES (@partition, @count::bigint, @bytes::bigint)
ON CONFLICT (partition) DO UPDATE SET last_position = log_partitions.last_position + EXCLUDED.last_position,
  bytes = log_partitions.bytes + EXCLUDED.bytes
RETURNING last_position;

-- name: InsertRecord :one
INSERT INTO log_records (partition, position, id, kind, activity, actor, object, sender, visibility, create_activity, relayed,
  ld_signature, proof, body, size)
VALUES (@partition, @position, @id, @kind, @activity, @actor, @object, @sender, @visibility, @create_activity, @relayed,
  @ld_signature, @proof, @body, @size)
RETURNING received_at;

-- name: ReadRecords :many
SELECT partition, position, id, kind, activity, actor, object, sender, visibility, create_activity, relayed, ld_signature, proof, body,
  received_at
FROM log_records WHERE partition = @partition AND position > @after ORDER BY position LIMIT @max;

-- name: Tail :many
SELECT last_position FROM log_partitions WHERE partition = @partition;

-- name: TrimRecords :one
WITH d AS (DELETE FROM log_records WHERE partition = @partition AND position <= @through RETURNING size)
SELECT count(*)::bigint AS records, coalesce(sum(size), 0)::bigint AS bytes FROM d;

-- name: ShrinkPartition :exec
UPDATE log_partitions SET bytes = bytes - @bytes WHERE partition = @partition;

-- name: Size :one
SELECT coalesce(sum(bytes), 0)::bigint FROM log_partitions;

-- name: Tails :many
SELECT partition, last_position FROM log_partitions;

-- name: Expired :one
-- The last position of the partition whose record was taken longer ago than the age, in seconds: before the first
-- that was not, read in the order of positions, so that only the expired are read.
SELECT coalesce(
  (SELECT r.position - 1 FROM log_records r
   WHERE r.partition = @partition AND r.received_at >= now() - make_interval(secs => @age_seconds::float8)
   ORDER BY r.position LIMIT 1),
  (SELECT max(m.position) FROM log_records m WHERE m.partition = @partition),
  0)::bigint;

-- name: Before :one
-- The last position of the partition before the first record taken at or after the time.
SELECT coalesce(
  (SELECT r.position - 1 FROM log_records r WHERE r.partition = @partition AND r.received_at >= @at
   ORDER BY r.position LIMIT 1),
  (SELECT p.last_position FROM log_partitions p WHERE p.partition = @partition),
  0)::bigint;

-- name: Ingest :execrows
INSERT INTO log_ingested (id) VALUES (@id) ON CONFLICT (id) DO NOTHING;

-- name: ForgetIngested :exec
DELETE FROM log_ingested WHERE at < now() - make_interval(secs => @age_seconds::float8);

-- name: Spill :exec
INSERT INTO log_spilled (id, data) VALUES (@id, @data) ON CONFLICT (id) DO NOTHING;

-- name: Spilled :many
SELECT data FROM log_spilled WHERE id = @id;

-- name: RemoveSpilled :exec
DELETE FROM log_spilled WHERE id = @id;

-- name: ForgetSpilled :exec
DELETE FROM log_spilled WHERE at < now() - make_interval(secs => @age_seconds::float8);

-- name: SetReceived :exec
-- For a record that was in another log.
UPDATE log_records SET received_at = @received_at WHERE partition = @partition AND position = @position;

-- name: ClearPartition :exec
DELETE FROM log_records WHERE partition = @partition;

-- name: PutPartition :exec
INSERT INTO log_partitions (partition, last_position, bytes) VALUES (@partition, @last_position, 0)
ON CONFLICT (partition) DO UPDATE SET last_position = excluded.last_position, bytes = 0;
