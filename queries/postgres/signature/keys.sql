-- name: RemoteKey :one
SELECT key_id, owner, format, material, fetched_at FROM remote_keys WHERE key_id = @key_id;

-- name: PutRemoteKey :exec
INSERT INTO remote_keys (key_id, owner, host, format, material, fetched_at)
VALUES (@key_id, @owner, @host, @format, @material, @fetched_at)
ON CONFLICT (key_id) DO UPDATE SET
  owner = excluded.owner, host = excluded.host, format = excluded.format, material = excluded.material,
  fetched_at = excluded.fetched_at;

-- name: TouchRemoteKey :exec
-- Records a fetch that found the key unchanged.
UPDATE remote_keys SET fetched_at = @fetched_at WHERE key_id = @key_id;
