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
INSERT INTO peer_schemes (host, scheme, updated_at) VALUES (@host, @scheme, now())
ON CONFLICT (host) DO UPDATE SET scheme = excluded.scheme, updated_at = excluded.updated_at;

-- name: KeyState :many
SELECT current_key_id, previous_key_id FROM relay_key_state WHERE id = 1;

-- name: PutKeyState :exec
INSERT INTO relay_key_state (id, current_key_id, previous_key_id) VALUES (1, @current_key_id, @previous_key_id)
ON CONFLICT (id) DO UPDATE SET current_key_id = excluded.current_key_id, previous_key_id = excluded.previous_key_id,
  updated_at = now();

-- name: ClearSwitches :exec
DELETE FROM relay_key_switches;

-- name: AddSwitch :exec
INSERT INTO relay_key_switches (host, inbox) VALUES (@host, @inbox) ON CONFLICT (host) DO NOTHING;

-- name: PendingSwitches :many
SELECT host FROM relay_key_switches ORDER BY host;

-- name: DueSwitches :many
-- Claims the participants whose time has come by putting them off for the hold.
UPDATE relay_key_switches SET next_at = now() + make_interval(secs => @hold_seconds::float8), attempts = attempts + CASE WHEN sent THEN 0 ELSE 1 END
WHERE host IN (SELECT s.host FROM relay_key_switches s WHERE s.next_at <= now() ORDER BY s.next_at LIMIT @max)
RETURNING host, inbox, sent, attempts;

-- name: SwitchSent :exec
UPDATE relay_key_switches SET sent = true, next_at = now() + make_interval(secs => @wait_seconds::float8), reason = '' WHERE host = @host;

-- name: SwitchRetry :exec
UPDATE relay_key_switches SET next_at = now() + make_interval(secs => @wait_seconds::float8), reason = @reason WHERE host = @host;

-- name: SwitchDone :exec
DELETE FROM relay_key_switches WHERE host = @host;
