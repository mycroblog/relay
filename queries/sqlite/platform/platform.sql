-- name: SchemaVersion :one
-- The version that `relay schema apply` recorded.
SELECT version FROM schema_state WHERE id = 1;

-- name: SetSchemaVersion :exec
INSERT INTO schema_state (id, version, applied_at) VALUES (1, @version, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT (id) DO UPDATE SET version = excluded.version, applied_at = excluded.applied_at;

-- name: InsertHost :exec
INSERT INTO instance (id, host) VALUES (1, @host) ON CONFLICT (id) DO NOTHING;

-- name: Host :one
SELECT host FROM instance WHERE id = 1;

-- name: InsertLogIdentity :exec
INSERT INTO log_identity (id, identity) VALUES (1, @identity) ON CONFLICT (id) DO NOTHING;

-- name: LogIdentity :many
SELECT identity FROM log_identity WHERE id = 1;

-- name: PutLogIdentity :exec
INSERT INTO log_identity (id, identity) VALUES (1, @identity) ON CONFLICT (id) DO UPDATE SET identity = excluded.identity;

-- name: SeeProcess :exec
INSERT INTO processes (role, id) VALUES (@role, @id) ON CONFLICT (role, id) DO UPDATE SET seen_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now');

-- name: ForgetProcesses :exec
DELETE FROM processes WHERE seen_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-' || CAST(@age_seconds AS TEXT) || ' seconds');

-- name: CountProcesses :one
SELECT count(*) FROM processes WHERE role = @role;

-- name: RemoveProcess :exec
DELETE FROM processes WHERE role = @role AND id = @id;
