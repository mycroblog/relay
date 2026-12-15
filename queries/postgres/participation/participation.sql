-- name: Settings :one
SELECT join_mode, display_name, summary FROM participation_settings WHERE id = 1;

-- name: PutSettings :exec
INSERT INTO participation_settings (id, join_mode, display_name, summary, updated_at)
VALUES (1, @join_mode, @display_name, @summary, now())
ON CONFLICT (id) DO UPDATE SET join_mode = excluded.join_mode, display_name = excluded.display_name,
  summary = excluded.summary, updated_at = excluded.updated_at;

-- name: Participant :one
SELECT * FROM participants WHERE host = @host;

-- name: LockParticipant :one
SELECT * FROM participants WHERE host = @host FOR UPDATE;

-- name: PutParticipant :exec
INSERT INTO participants (host, actor, inbox, method, follow_id, follow_activity, approval, delivery, accept_delivered,
  follow_back_id, follow_back_state, version, delivering_since)
VALUES (@host, @actor, @inbox, @method, @follow_id, @follow_activity, @approval, @delivery, @accept_delivered,
  @follow_back_id, @follow_back_state, @version, CASE WHEN @delivery = 'delivering' THEN now() END)
ON CONFLICT (host) DO UPDATE SET actor = excluded.actor, inbox = excluded.inbox, method = excluded.method,
  follow_id = excluded.follow_id, follow_activity = excluded.follow_activity, approval = excluded.approval,
  delivery = excluded.delivery, accept_delivered = excluded.accept_delivered,
  follow_back_id = excluded.follow_back_id, follow_back_state = excluded.follow_back_state,
  version = excluded.version,
  delivering_since = CASE WHEN excluded.delivery = '' THEN NULL
    WHEN excluded.delivery = 'delivering' AND participants.delivering_since IS NULL THEN now()
    ELSE participants.delivering_since END,
  updated_at = now();

-- name: Participants :many
SELECT * FROM participants WHERE (@approval::text = '' OR approval = @approval) ORDER BY host;

-- name: CountFollowers :one
SELECT count(*) FROM participants WHERE approval = 'accepted';

-- name: CountFollowing :one
SELECT count(*) FROM participants WHERE follow_back_id <> '' AND follow_back_state = 'accepted';

-- name: SetSoftware :exec
UPDATE participants SET software_name = @software_name, software_version = @software_version,
  software_checked_at = now() WHERE host = @host;

-- name: SoftwareDue :many
-- The accepted participants whose software was not read within the interval.
SELECT host FROM participants
WHERE approval = 'accepted' AND (software_checked_at IS NULL OR software_checked_at < now() - make_interval(secs => @interval_seconds::float8))
ORDER BY software_checked_at NULLS FIRST LIMIT @max_rows;

-- name: SetLastResponseError :exec
UPDATE participants SET last_response_error = @last_response_error WHERE host = @host;

-- name: ReserveResponse :exec
INSERT INTO participant_responses (host, kind, version, inbox, body, send_at)
VALUES (@host, @kind, @version, @inbox, @body, now() + make_interval(secs => @delay_seconds::float8));

-- name: ClaimResponse :one
-- Takes the first response of a server whose turn has come: the oldest of its server, due, and not leased.
UPDATE participant_responses r SET lease_until = now() + make_interval(secs => @lease_seconds::float8),
  lease_token = @lease_token, attempts = r.attempts + 1
WHERE r.id = (
  SELECT h.id FROM participant_responses h
  WHERE h.send_at <= now() AND (h.lease_until IS NULL OR h.lease_until < now())
    AND NOT EXISTS (SELECT 1 FROM participant_responses e WHERE e.host = h.host AND e.id < h.id)
  ORDER BY h.send_at, h.id LIMIT 1 FOR UPDATE SKIP LOCKED)
RETURNING r.id, r.host, r.kind, r.version, r.inbox, r.body, r.attempts, r.created_at;

-- name: DeleteResponse :execrows
DELETE FROM participant_responses WHERE id = @id AND lease_token = @lease_token;

-- name: RetryResponse :execrows
UPDATE participant_responses SET send_at = now() + make_interval(secs => @delay_seconds::float8), lease_until = NULL,
  lease_token = '', last_error = @last_error
WHERE id = @id AND lease_token = @lease_token;

-- name: PendingResponses :one
SELECT count(*) FROM participant_responses WHERE host = @host;

-- name: Blocks :many
SELECT domain FROM domain_blocks ORDER BY domain;

-- name: AddBlock :exec
INSERT INTO domain_blocks (domain, reason) VALUES (@domain, @reason)
ON CONFLICT (domain) DO UPDATE SET reason = excluded.reason;

-- name: RemoveBlock :execrows
DELETE FROM domain_blocks WHERE domain = @domain;

-- name: SetCondition :exec
UPDATE participants SET condition = @condition, updated_at = now() WHERE host = @host;

-- name: AddMove :exec
INSERT INTO participant_moves (host, moved_at, conditioned) VALUES (@host, now(), @conditioned)
ON CONFLICT (host, moved_at) DO UPDATE SET conditioned = excluded.conditioned;

-- name: Moves :many
SELECT host, moved_at, conditioned FROM participant_moves ORDER BY host, moved_at;

-- name: ForgetMoves :execrows
DELETE FROM participant_moves WHERE moved_at < now() - make_interval(secs => @age_seconds::float8);

-- name: BlockList :many
SELECT domain, reason, created_at FROM domain_blocks ORDER BY domain;

-- name: Block :one
SELECT domain, reason, created_at FROM domain_blocks WHERE domain = @domain;
