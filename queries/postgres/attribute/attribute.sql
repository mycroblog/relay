-- name: FillRows :one
SELECT count(*) FROM attribute_fill;

-- name: AddFill :exec
INSERT INTO attribute_fill (partition) VALUES (@partition) ON CONFLICT (partition) DO NOTHING;

-- name: ClaimFill :many
-- Takes the partitions that no one holds, the least filled first.
UPDATE attribute_fill SET generation = generation + 1, leased_until = now() + make_interval(secs => @hold_seconds::float8)
WHERE leased_until < now() AND partition IN (
  SELECT f.partition FROM attribute_fill f WHERE f.leased_until < now() AND f.partition = ANY(@among::integer[]) ORDER BY f.leased_until, f.partition
  LIMIT @max FOR UPDATE SKIP LOCKED)
RETURNING partition, position, generation;

-- name: RenewFill :many
UPDATE attribute_fill SET position = GREATEST(position, @position), leased_until = now() + make_interval(secs => @hold_seconds::float8)
WHERE partition = @partition AND generation = @generation AND leased_until >= now()
RETURNING partition, position, generation;

-- name: ReleaseFill :exec
UPDATE attribute_fill SET leased_until = now() WHERE partition = @partition AND generation = @generation;

-- name: FillPositions :many
SELECT partition, position FROM attribute_fill;

-- name: PutEntry :exec
INSERT INTO attribute_entries (object, record, received_at, known, tags, langs, expires_at)
VALUES (@object, @record, @received_at, @known, @tags, @langs, @expires_at)
ON CONFLICT (object, record) DO UPDATE SET known = excluded.known, tags = excluded.tags, langs = excluded.langs,
  expires_at = excluded.expires_at;

-- name: Entries :many
SELECT object, record, received_at, known, tags, langs, expires_at FROM attribute_entries
WHERE object = ANY(@objects::text[]) AND expires_at > now()
ORDER BY object, received_at, record;

-- name: TrimEntries :execrows
DELETE FROM attribute_entries WHERE ctid IN (
  SELECT e.ctid FROM attribute_entries e WHERE e.expires_at <= now() LIMIT @max);
