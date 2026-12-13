-- SPDX-License-Identifier: AGPL-3.0-only

-- name: AdvancePartition :one
-- Gives count positions in the partition, and holds its row until the transaction ends.
INSERT INTO log_partitions (partition, last_position, bytes) VALUES (@partition, @count::bigint, @bytes::bigint)
ON CONFLICT (partition) DO UPDATE SET last_position = log_partitions.last_position + EXCLUDED.last_position,
  bytes = log_partitions.bytes + EXCLUDED.bytes
RETURNING last_position;

-- name: InsertRecord :one
INSERT INTO log_records (partition, position, id, kind, activity, actor, object, sender, visibility, relayed,
  ld_signature, proof, body, size)
VALUES (@partition, @position, @id, @kind, @activity, @actor, @object, @sender, @visibility, @relayed,
  @ld_signature, @proof, @body, @size)
RETURNING received_at;

-- name: ReadRecords :many
SELECT partition, position, id, kind, activity, actor, object, sender, visibility, relayed, ld_signature, proof, body,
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
