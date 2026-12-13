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

-- name: PeerScheme :one
SELECT scheme FROM peer_schemes WHERE host = @host;

-- name: SetPeerScheme :exec
INSERT INTO peer_schemes (host, scheme, updated_at) VALUES (@host, @scheme, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT (host) DO UPDATE SET scheme = excluded.scheme, updated_at = excluded.updated_at;
