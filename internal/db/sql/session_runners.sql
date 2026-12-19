-- name: InsertSessionRunner :execrows
INSERT INTO session_runners (
    session_id,
    instance_id,
    pid,
    start_token,
    claimed_at
) VALUES (
    ?, ?, ?, ?, ?
)
ON CONFLICT (session_id) DO NOTHING;

-- name: GetSessionRunner :one
SELECT *
FROM session_runners
WHERE session_id = ?;

-- name: TakeOverSessionRunner :execrows
UPDATE session_runners
SET
    instance_id = sqlc.arg(instance_id),
    pid = sqlc.arg(pid),
    start_token = sqlc.arg(start_token),
    claimed_at = sqlc.arg(claimed_at)
WHERE session_id = sqlc.arg(session_id)
    AND instance_id = sqlc.arg(old_instance_id)
    AND pid = sqlc.arg(old_pid)
    AND start_token = sqlc.arg(old_start_token);

-- name: DeleteSessionRunner :exec
DELETE FROM session_runners
WHERE session_id = ? AND instance_id = ?;

-- name: ListInstanceSessionRunners :many
SELECT session_id
FROM session_runners
WHERE instance_id = ?
ORDER BY session_id;
