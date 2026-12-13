-- SPDX-License-Identifier: AGPL-3.0-only

-- name: AdvancePartition :one
-- Gives count positions in the partition.
INSERT INTO log_partitions (partition, last_position, bytes) VALUES (@partition, @count, @bytes)
ON CONFLICT (partition) DO UPDATE SET last_position = log_partitions.last_position + excluded.last_position,
  bytes = log_partitions.bytes + excluded.bytes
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

-- name: TrimmedSize :one
SELECT count(*) AS records, CAST(coalesce(sum(size), 0) AS INTEGER) AS bytes
FROM log_records WHERE partition = @partition AND position <= @through;

-- name: TrimRecords :exec
DELETE FROM log_records WHERE partition = @partition AND position <= @through;

-- name: ShrinkPartition :exec
UPDATE log_partitions SET bytes = bytes - @bytes WHERE partition = @partition;

-- name: Size :one
SELECT CAST(coalesce(sum(bytes), 0) AS INTEGER) FROM log_partitions;
