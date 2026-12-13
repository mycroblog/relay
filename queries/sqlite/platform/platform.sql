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
