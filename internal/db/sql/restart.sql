-- name: InsertResumeMarker :exec
INSERT INTO resume_markers (
    instance_id,
    pid,
    start_token,
    session_id,
    turn_id,
    assistant_message_id,
    leaf_message_id,
    call_id,
    last_step_finished,
    due_to_compact,
    deferred_calls,
    agent_type,
    provider,
    model,
    wake,
    harness_prompt,
    user_turn,
    unwatched,
    continues_user_turn,
    close_lead,
    last_question,
    created_at
) VALUES (
    ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
);

-- name: ListResumeMarkers :many
SELECT *
FROM resume_markers
WHERE instance_id = ?
ORDER BY id;

-- name: ListSessionResumeMarkers :many
SELECT *
FROM resume_markers
WHERE session_id = sqlc.arg(session_id)
ORDER BY id;

-- name: AttemptResumeMarker :one
UPDATE resume_markers
SET attempts = attempts + 1
WHERE id = ?
RETURNING attempts;

-- name: RefundResumeMarkerAttempt :exec
UPDATE resume_markers
SET attempts = MAX(attempts - 1, 0)
WHERE id = ?;

-- name: DeleteResumeMarker :exec
DELETE FROM resume_markers
WHERE id = ?;

-- name: HasCallResumeMarker :one
SELECT EXISTS (
    SELECT 1 FROM resume_markers WHERE call_id = sqlc.arg(call_id)
);

-- name: GetCallResumeMarker :one
SELECT *
FROM resume_markers
WHERE call_id = sqlc.arg(call_id)
ORDER BY id DESC
LIMIT 1;

-- name: InsertRestartCarry :exec
-- items is a JSON array of {session_id, payload} objects, written in order
-- by one statement so a batch is carried whole or not at all.
INSERT INTO restart_carry (
    instance_id,
    pid,
    start_token,
    session_id,
    kind,
    payload,
    created_at
)
SELECT
    CAST(sqlc.arg(instance_id) AS TEXT),
    CAST(sqlc.arg(pid) AS INTEGER),
    CAST(sqlc.arg(start_token) AS INTEGER),
    json_extract(item.value, '$.session_id'),
    CAST(sqlc.arg(kind) AS TEXT),
    json_extract(item.value, '$.payload'),
    CAST(sqlc.arg(created_at) AS INTEGER)
FROM (SELECT CAST(sqlc.arg(items) AS TEXT) AS items) AS batch, json_each(batch.items) AS item
ORDER BY item.key;

-- name: ListRestartCarry :many
SELECT *
FROM restart_carry
WHERE instance_id = ? AND kind = ?
ORDER BY id;

-- name: AttemptRestartCarry :one
UPDATE restart_carry
SET attempts = attempts + 1
WHERE id = ?
RETURNING attempts;

-- name: RefundRestartCarryAttempt :exec
UPDATE restart_carry
SET attempts = MAX(attempts - 1, 0)
WHERE id = ?;

-- name: DeleteRestartCarry :exec
DELETE FROM restart_carry
WHERE id = ?;

-- name: ListRestartOwners :many
SELECT instance_id, pid, start_token FROM resume_markers
UNION
SELECT instance_id, pid, start_token FROM restart_carry
ORDER BY instance_id;
