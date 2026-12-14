-- SPDX-License-Identifier: AGPL-3.0-only

-- name: Settings :one
SELECT condition, retention_seconds, log_limit, attribute_retention_seconds FROM intake_settings WHERE id = 1;

-- name: PutSettings :exec
INSERT INTO intake_settings (id, condition, retention_seconds, log_limit, attribute_retention_seconds)
VALUES (1, @condition, @retention_seconds, @log_limit, @attribute_retention_seconds)
ON CONFLICT (id) DO UPDATE SET condition = EXCLUDED.condition, retention_seconds = EXCLUDED.retention_seconds,
  log_limit = EXCLUDED.log_limit, attribute_retention_seconds = EXCLUDED.attribute_retention_seconds, updated_at = now();

-- name: HoldActivity :many
-- Holds an activity that no one holds and that was not taken, or whose row expired. No row: it is held or taken.
INSERT INTO intake_activities (key, state, token, expires_at)
VALUES (@key, 'holding', @token, now() + make_interval(secs => @hold_seconds::float8))
ON CONFLICT (key) DO UPDATE SET state = 'holding', token = EXCLUDED.token, expires_at = EXCLUDED.expires_at
WHERE intake_activities.expires_at <= now()
RETURNING state;

-- name: ActivityState :many
SELECT state FROM intake_activities WHERE key = @key AND expires_at > now();

-- name: ReleaseActivity :exec
DELETE FROM intake_activities WHERE key = @key AND token = @token AND state = 'holding';

-- name: TakeActivity :exec
INSERT INTO intake_activities (key, state, token, expires_at)
VALUES (@key, 'taken', '', now() + make_interval(secs => @keep_seconds::float8))
ON CONFLICT (key) DO UPDATE SET state = 'taken', token = '', expires_at = EXCLUDED.expires_at;

-- name: Mark :exec
-- Remembers a URI, for the longest of the times it was given, with the last value that is not empty.
INSERT INTO intake_marks (kind, key, value, expires_at)
VALUES (@kind, @key, @value, now() + make_interval(secs => @keep_seconds::float8))
ON CONFLICT (kind, key) DO UPDATE SET expires_at = GREATEST(intake_marks.expires_at, EXCLUDED.expires_at),
  value = CASE WHEN EXCLUDED.value <> '' THEN EXCLUDED.value ELSE intake_marks.value END;

-- name: Marks :many
SELECT kind, value FROM intake_marks
WHERE expires_at > now() AND ((kind IN ('deleted-post', 'relayed-post') AND key = @post) OR (kind = 'deleted-author' AND key = @author));

-- name: SweepActivities :execrows
DELETE FROM intake_activities WHERE key IN (SELECT a.key FROM intake_activities a WHERE a.expires_at < now() LIMIT @max);

-- name: SweepMarks :execrows
DELETE FROM intake_marks WHERE (kind, key) IN (SELECT m.kind, m.key FROM intake_marks m WHERE m.expires_at < now() LIMIT @max);
