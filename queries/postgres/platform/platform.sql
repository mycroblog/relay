-- name: SchemaVersion :one
-- The version that `relay schema apply` recorded.
SELECT version FROM schema_state WHERE id = 1;

-- name: ClaimHost :one
-- Records the host when there is none, and returns the recorded one.
WITH ins AS (
  INSERT INTO instance (id, host) VALUES (1, @host) ON CONFLICT (id) DO NOTHING RETURNING host
)
SELECT host FROM ins UNION ALL SELECT host FROM instance WHERE id = 1 LIMIT 1;

-- name: InsertLogIdentity :exec
INSERT INTO log_identity (id, identity) VALUES (1, @identity) ON CONFLICT (id) DO NOTHING;

-- name: LogIdentity :many
SELECT identity FROM log_identity WHERE id = 1;

-- name: PutLogIdentity :exec
INSERT INTO log_identity (id, identity) VALUES (1, @identity) ON CONFLICT (id) DO UPDATE SET identity = excluded.identity;

-- name: SeeProcess :exec
INSERT INTO processes (role, id) VALUES (@role, @id) ON CONFLICT (role, id) DO UPDATE SET seen_at = now();

-- name: ForgetProcesses :exec
DELETE FROM processes WHERE seen_at < now() - make_interval(secs => @age_seconds::float8);

-- name: CountProcesses :one
SELECT count(*) FROM processes WHERE role = @role;

-- name: RemoveProcess :exec
DELETE FROM processes WHERE role = @role AND id = @id;
