-- SPDX-License-Identifier: AGPL-3.0-only

-- name: AddChange :exec
INSERT INTO participation_changes (changed_at, who_kind, who_id, who_name, action, target, old_value, new_value)
VALUES (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), @who_kind, @who_id, @who_name, @action, @target, @old_value, @new_value);

-- name: Changes :many
SELECT id, changed_at, who_kind, who_id, who_name, action, target, old_value, new_value FROM participation_changes
WHERE (CAST(@target AS TEXT) = '' OR target = CAST(@target AS TEXT))
  AND (changed_at < CAST(@until_at AS TEXT) OR (changed_at = CAST(@until_at AS TEXT) AND id < CAST(@until_id AS INTEGER)))
ORDER BY changed_at DESC, id DESC
LIMIT CAST(@lim AS INTEGER);
