-- SPDX-License-Identifier: AGPL-3.0-only

-- name: Operators :many
SELECT id, name, handle, created_at FROM operators ORDER BY created_at, id;

-- name: Operator :one
SELECT id, name, handle, created_at FROM operators WHERE id = @id;

-- name: OperatorByHandle :one
SELECT id, name, handle, created_at FROM operators WHERE handle = @handle;

-- name: OperatorByIdentity :one
SELECT o.id, o.name, o.handle, o.created_at FROM operators o JOIN operator_identities i ON i.operator = o.id
WHERE i.issuer = @issuer AND i.subject = @subject;

-- name: LockOperators :many
SELECT id FROM operators ORDER BY id FOR UPDATE;

-- name: LockOperator :many
SELECT id FROM operators WHERE id = @id FOR UPDATE;

-- name: AddOperator :exec
INSERT INTO operators (id, name, handle) VALUES (@id, @name, @handle);

-- name: RemoveOperator :execrows
DELETE FROM operators WHERE id = @id;

-- name: UseInvitation :many
DELETE FROM operator_invitations WHERE hash = @hash AND expires_at > now() RETURNING kind, name, invited_by;

-- name: Invitation :many
SELECT kind, name, invited_by, expires_at FROM operator_invitations WHERE hash = @hash AND expires_at > now();

-- name: AddInvitation :exec
INSERT INTO operator_invitations (hash, kind, name, invited_by, expires_at)
VALUES (@hash, @kind, @name, @invited_by, now() + make_interval(secs => @ttl_seconds::float8));

-- name: Passkeys :many
SELECT id, operator, name, data, created_at, used_at FROM operator_passkeys WHERE operator = @operator ORDER BY created_at, id;

-- name: Passkey :many
SELECT id, operator, name, data, created_at, used_at FROM operator_passkeys WHERE id = @id;

-- name: AddPasskey :exec
INSERT INTO operator_passkeys (id, operator, name, data) VALUES (@id, @operator, @name, @data);

-- name: UsePasskey :exec
UPDATE operator_passkeys SET data = @data, used_at = now() WHERE id = @id;

-- name: RemovePasskey :execrows
DELETE FROM operator_passkeys WHERE operator = @operator AND id = @id;

-- name: CountLogins :one
SELECT ((SELECT count(*) FROM operator_passkeys p WHERE p.operator = @operator)
  + (SELECT count(*) FROM operator_identities i WHERE i.operator = @operator))::bigint AS logins;

-- name: Identities :many
SELECT issuer, subject, operator, created_at FROM operator_identities WHERE operator = @operator ORDER BY created_at, issuer, subject;

-- name: AddIdentity :exec
INSERT INTO operator_identities (issuer, subject, operator) VALUES (@issuer, @subject, @operator);

-- name: RemoveIdentity :execrows
DELETE FROM operator_identities WHERE operator = @operator AND issuer = @issuer AND subject = @subject;

-- name: AddSession :exec
INSERT INTO admin_sessions (hash, kind, operator, host, name, expires_at, idle_until)
VALUES (@hash, @kind, sqlc.narg(operator), @host, @name, now() + make_interval(secs => @life_seconds::float8),
  now() + make_interval(secs => LEAST(@life_seconds::float8, @idle_seconds::float8)));

-- name: TouchSession :many
UPDATE admin_sessions SET idle_until = LEAST(expires_at, now() + make_interval(secs => @idle_seconds::float8))
WHERE hash = @hash AND expires_at > now() AND idle_until > now()
RETURNING kind, operator, host, name, expires_at;

-- name: RemoveSession :exec
DELETE FROM admin_sessions WHERE hash = @hash;

-- name: AddToken :exec
INSERT INTO api_tokens (id, hash, name, write, operator, expires_at) VALUES (@id, @hash, @name, @write, @operator, @expires_at);

-- name: Tokens :many
SELECT id, name, write, operator, expires_at, created_at, used_at FROM api_tokens ORDER BY created_at, id;

-- name: Token :many
SELECT id, name, write, operator, expires_at, created_at, used_at FROM api_tokens WHERE id = @id;

-- name: UseToken :many
UPDATE api_tokens SET used_at = now() WHERE hash = @hash AND expires_at > now()
RETURNING id, name, write, operator, expires_at, created_at;

-- name: RemoveToken :execrows
DELETE FROM api_tokens WHERE id = @id;

-- name: PutCeremony :exec
INSERT INTO admin_ceremonies (hash, data, expires_at) VALUES (@hash, @data, now() + make_interval(secs => @ttl_seconds::float8));

-- name: TakeCeremony :many
DELETE FROM admin_ceremonies WHERE hash = @hash AND expires_at > now() RETURNING data;

-- name: Client :many
SELECT host, redirect, client_id, client_secret, authorize_url, token_url, revoke_url, scope, pkce
FROM admin_oauth_clients WHERE host = @host AND redirect = @redirect;

-- name: PutClient :exec
INSERT INTO admin_oauth_clients (host, redirect, client_id, client_secret, authorize_url, token_url, revoke_url, scope, pkce)
VALUES (@host, @redirect, @client_id, @client_secret, @authorize_url, @token_url, @revoke_url, @scope, @pkce)
ON CONFLICT (host, redirect) DO UPDATE SET client_id = excluded.client_id, client_secret = excluded.client_secret,
  authorize_url = excluded.authorize_url, token_url = excluded.token_url, revoke_url = excluded.revoke_url,
  scope = excluded.scope, pkce = excluded.pkce, created_at = now();

-- name: PutProof :exec
INSERT INTO admin_domain_proofs (host, value, expires_at) VALUES (@host, @value, now() + make_interval(secs => @ttl_seconds::float8))
ON CONFLICT (host) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at;

-- name: Proof :many
SELECT value FROM admin_domain_proofs WHERE host = @host AND expires_at > now();

-- name: SweepSessions :exec
DELETE FROM admin_sessions WHERE expires_at <= now() OR idle_until <= now();

-- name: SweepCeremonies :exec
DELETE FROM admin_ceremonies WHERE expires_at <= now();

-- name: SweepProofs :exec
DELETE FROM admin_domain_proofs WHERE expires_at <= now();

-- name: SweepInvitations :exec
DELETE FROM operator_invitations WHERE expires_at <= now();

-- name: SweepTokens :exec
DELETE FROM api_tokens WHERE expires_at <= now();

-- name: AddChange :exec
INSERT INTO admin_changes (who_kind, who_id, who_name, action, target, old_value, new_value)
VALUES (@who_kind, @who_id, @who_name, @action, @target, @old_value, @new_value);

-- name: Changes :many
SELECT id, changed_at, who_kind, who_id, who_name, action, target, old_value, new_value FROM admin_changes
WHERE (@target::text = '' OR target = @target::text)
  AND (changed_at < @until_at::timestamptz OR (changed_at = @until_at::timestamptz AND id < @until_id::bigint))
ORDER BY changed_at DESC, id DESC
LIMIT @lim::integer;
