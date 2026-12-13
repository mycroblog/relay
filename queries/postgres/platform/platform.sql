-- name: SchemaVersion :one
-- The version that `relay schema apply` recorded.
SELECT version FROM schema_state WHERE id = 1;

-- name: ClaimHost :one
-- Records the host when there is none, and returns the recorded one.
WITH ins AS (
  INSERT INTO instance (id, host) VALUES (1, @host) ON CONFLICT (id) DO NOTHING RETURNING host
)
SELECT host FROM ins UNION ALL SELECT host FROM instance WHERE id = 1 LIMIT 1;
