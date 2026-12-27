-- name: CreateSubagent :exec
INSERT INTO subagents (
    session_id,
    parent_session_id,
    handle,
    origin,
    agent_type,
    depth,
    provider,
    model,
    created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, strftime('%s', 'now'));

-- name: SubagentHandleExists :one
SELECT EXISTS (
    SELECT 1 FROM subagents WHERE parent_session_id = ? AND handle = ?
);

-- name: GetSubagent :one
SELECT * FROM subagents WHERE session_id = ? LIMIT 1;

-- name: GetSubagentByHandle :one
SELECT * FROM subagents WHERE parent_session_id = ? AND handle = ? LIMIT 1;

-- name: CreateSubagentCall :exec
INSERT INTO subagent_calls (id, session_id, kind, background, state, instance_id, pid, instance_start_token, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, strftime('%s', 'now'));

-- name: GetSubagentCall :one
SELECT * FROM subagent_calls WHERE id = ? LIMIT 1;

-- name: ListSubagentCallsByID :many
SELECT * FROM subagent_calls WHERE id IN (sqlc.slice(ids));

-- name: ListSubagentCallResults :many
SELECT result FROM subagent_calls
WHERE session_id = ? AND result != ''
ORDER BY created_at, rowid;

-- name: ListSubagentCalls :many
SELECT * FROM subagent_calls
WHERE session_id = ?
ORDER BY created_at, rowid;

-- name: AddSessionCost :execrows
UPDATE sessions SET cost = cost + sqlc.arg(delta) WHERE id = sqlc.arg(id);

-- name: AddSubagentCallCost :exec
UPDATE subagent_calls SET cost = cost + sqlc.arg(delta) WHERE id = sqlc.arg(id);

-- name: FinishSubagentCall :exec
UPDATE subagent_calls SET finished_at = strftime('%s', 'now') WHERE id = ?;

-- name: MarkChildCostRolledUp :exec
UPDATE sessions SET cost_rolled_up = cost WHERE id = ?;

-- name: EndBackgroundSubagentCall :execrows
UPDATE subagent_calls
SET state = sqlc.arg(state), result = sqlc.arg(result), finished_at = strftime('%s', 'now')
WHERE id = sqlc.arg(id) AND instance_id = sqlc.arg(instance_id) AND state = 'running';

-- name: TakeOverBackgroundSubagentCall :execrows
UPDATE subagent_calls
SET instance_id = sqlc.arg(instance_id), pid = sqlc.arg(pid), instance_start_token = sqlc.arg(instance_start_token)
WHERE id = sqlc.arg(id) AND instance_id = sqlc.arg(from_instance_id) AND state = 'running';

-- name: ClaimSubagentNotice :execrows
UPDATE subagent_calls SET notified_at = sqlc.arg(notified_at)
WHERE id = sqlc.arg(id) AND notified_at IS NULL AND background = 1 AND state NOT IN ('', 'running');

-- name: ListPendingBackgroundCalls :many
SELECT
    subagent_calls.id,
    subagent_calls.session_id,
    subagent_calls.state,
    subagent_calls.instance_id,
    subagent_calls.pid,
    subagent_calls.instance_start_token,
    subagents.parent_session_id,
    subagents.handle,
    subagents.agent_type,
    sessions.title
FROM subagent_calls
JOIN subagents ON subagents.session_id = subagent_calls.session_id
JOIN sessions ON sessions.id = subagent_calls.session_id
WHERE subagent_calls.background = 1 AND subagent_calls.notified_at IS NULL
ORDER BY subagent_calls.created_at, subagent_calls.id;

-- name: SetSubagentCallStart :exec
INSERT INTO background_starts (session_id, source_id, message_id)
SELECT sqlc.arg(session_id), sqlc.arg(call_id), sqlc.arg(message_id)
WHERE EXISTS (SELECT 1 FROM subagent_calls WHERE subagent_calls.id = sqlc.arg(call_id) AND subagent_calls.background = 1)
ON CONFLICT (session_id, source_id) DO UPDATE SET message_id = excluded.message_id;

-- name: SetBackgroundJobStart :exec
INSERT INTO background_starts (session_id, source_id, message_id)
SELECT sqlc.arg(session_id), sqlc.arg(job_id), sqlc.arg(message_id)
WHERE EXISTS (SELECT 1 FROM background_jobs WHERE background_jobs.id = sqlc.arg(job_key) AND background_jobs.session_id = sqlc.arg(session_id))
ON CONFLICT (session_id, source_id) DO UPDATE SET message_id = excluded.message_id;

-- name: ListPendingStarts :many
SELECT background_starts.source_id, background_starts.message_id
FROM background_starts
WHERE background_starts.session_id = ?
  AND NOT EXISTS (
    SELECT 1 FROM subagent_calls
    WHERE subagent_calls.id = background_starts.source_id AND subagent_calls.notified_at IS NOT NULL
  );
