-- SPDX-License-Identifier: AGPL-3.0-only

-- name: AddChange :exec
INSERT INTO participation_changes (who_kind, who_id, who_name, action, target, old_value, new_value)
VALUES (@who_kind, @who_id, @who_name, @action, @target, @old_value, @new_value);

-- name: Changes :many
SELECT id, changed_at, who_kind, who_id, who_name, action, target, old_value, new_value FROM participation_changes
WHERE (@target::text = '' OR target = @target::text)
  AND (changed_at < @until_at::timestamptz OR (changed_at = @until_at::timestamptz AND id < @until_id::bigint))
ORDER BY changed_at DESC, id DESC
LIMIT @lim::integer;
