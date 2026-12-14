-- name: FillRows :one
SELECT count(*) FROM attribute_fill;

-- name: AddFill :exec
INSERT INTO attribute_fill (partition) VALUES (@partition) ON CONFLICT (partition) DO NOTHING;

-- name: ClaimFill :many
UPDATE attribute_fill SET generation = generation + 1,
  leased_until = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(@hold_seconds AS TEXT) || ' seconds')
WHERE partition IN (
  SELECT f.partition FROM attribute_fill f WHERE f.leased_until < strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
    AND f.partition IN (SELECT value FROM json_each(@among))
  ORDER BY f.leased_until, f.partition LIMIT @max)
RETURNING partition, position, generation;

-- name: RenewFill :many
UPDATE attribute_fill SET position = max(position, CAST(@position AS INTEGER)),
  leased_until = strftime('%Y-%m-%dT%H:%M:%fZ', 'now', CAST(@hold_seconds AS TEXT) || ' seconds')
WHERE partition = @partition AND generation = @generation AND leased_until >= strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
RETURNING partition, position, generation;

-- name: ReleaseFill :exec
UPDATE attribute_fill SET leased_until = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE partition = @partition AND generation = @generation;

-- name: FillPositions :many
SELECT partition, position FROM attribute_fill;

-- name: PutEntry :exec
INSERT INTO attribute_entries (object, record, received_at, known, tags, langs, expires_at)
VALUES (@object, @record, @received_at, @known, @tags, @langs, @expires_at)
ON CONFLICT (object, record) DO UPDATE SET known = excluded.known, tags = excluded.tags, langs = excluded.langs,
  expires_at = excluded.expires_at;

-- name: Entries :many
SELECT object, record, received_at, known, tags, langs, expires_at FROM attribute_entries
WHERE object IN (sqlc.slice('objects')) AND expires_at > strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
ORDER BY object, received_at, record;

-- name: TrimEntries :execrows
DELETE FROM attribute_entries WHERE rowid IN (
  SELECT e.rowid FROM attribute_entries e WHERE e.expires_at <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now') LIMIT @max);
