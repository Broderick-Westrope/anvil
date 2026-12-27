-- name: GetChiefSessionID :one
SELECT session_id FROM chief_session WHERE id = 1;

-- name: CountChiefOpenLeads :one
SELECT COUNT(*) FROM leads
WHERE closed_at IS NULL AND chief_session_id = (SELECT session_id FROM chief_session WHERE id = 1);

-- name: MarkChiefSession :exec
INSERT INTO chief_session (id, session_id, updated_at) VALUES (1, sqlc.arg(session_id), sqlc.arg(updated_at))
ON CONFLICT (id) DO UPDATE SET session_id = excluded.session_id, updated_at = excluded.updated_at;

-- name: SessionDeletionBlockers :one
SELECT
    CAST(EXISTS (SELECT 1 FROM chief_session WHERE chief_session.session_id = sqlc.arg(session_id)) AS INTEGER) AS chief,
    CAST(EXISTS (SELECT 1 FROM leads WHERE leads.session_id = sqlc.arg(session_id) AND leads.closed_at IS NULL) AS INTEGER) AS open_lead;

-- name: CreateLead :exec
INSERT INTO leads (session_id, chief_session_id, label, command, arguments, command_location, interactive, created_at, asked)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetLead :one
SELECT * FROM leads WHERE session_id = ?;

-- name: MarkLeadViewed :exec
UPDATE leads SET viewed_at = sqlc.arg(viewed_at) WHERE session_id = sqlc.arg(session_id);

-- name: CloseLead :exec
UPDATE leads SET closed_at = sqlc.arg(closed_at) WHERE session_id = sqlc.arg(session_id) AND closed_at IS NULL;

-- name: ListCloseBlockers :many
SELECT id FROM lead_questions
WHERE lead_session_id = sqlc.arg(lead_session_id) AND (id > sqlc.arg(last_question) OR state IN ('open', 'proposed'))
ORDER BY id;

-- name: ListChiefLeads :many
SELECT
    l.session_id,
    CAST(COALESCE(sa.handle, '') AS TEXT) AS handle,
    CAST(COALESCE(s.title, '') AS TEXT) AS title,
    -- Leads from before the label column show their session's title.
    CAST(COALESCE(NULLIF(l.label, ''), s.title, '') AS TEXT) AS label,
    l.command,
    l.arguments,
    l.interactive,
    l.created_at,
    l.viewed_at,
    l.closed_at,
    l.asked,
    CAST(COALESCE(s.cost, 0) AS REAL) AS cost,
    CAST(COALESCE(s.leaf_message_id, '') AS TEXT) AS leaf_message_id,
    CAST(COALESCE(c.id, '') AS TEXT) AS last_call_id,
    CAST(COALESCE(c.state, '') AS TEXT) AS last_call_state,
    CAST(COALESCE(c.created_at, 0) * 1000 AS INTEGER) AS last_call_started_at,
    CAST(COALESCE(c.finished_at, 0) * 1000 AS INTEGER) AS finished_at,
    CAST(COALESCE(c.instance_id, '') AS TEXT) AS last_call_instance_id,
    CAST(COALESCE(c.pid, 0) AS INTEGER) AS last_call_pid,
    CAST(COALESCE(c.instance_start_token, 0) AS INTEGER) AS last_call_start_token,
    -- The call before the latest, which on a closed lead is the last of
    -- its work, since the latest is its close.
    CAST(COALESCE(p.state, '') AS TEXT) AS prev_call_state,
    CAST(COALESCE(p.finished_at, 0) * 1000 AS INTEGER) AS prev_call_finished_at,
    -- Only a finished or failed call's report is read, capped, since every
    -- lead is listed on each refresh.
    CAST(CASE WHEN c.state IN ('completed', 'failed') THEN substr(c.result, 1, 16384) ELSE '' END AS TEXT) AS last_call_result,
    -- When its latest question that reached the user was asked, in any
    -- state: one the chief answered or dismissed itself never did.
    CAST(COALESCE((SELECT MAX(q.created_at) FROM lead_questions q
        WHERE q.lead_session_id = l.session_id AND q.chief_verdict NOT IN ('answered', 'dismissed')), 0) AS INTEGER) AS last_question_at
FROM leads l
LEFT JOIN subagents sa ON sa.session_id = l.session_id
LEFT JOIN sessions s ON s.id = l.session_id
LEFT JOIN subagent_calls c ON c.rowid = (
    SELECT rowid FROM subagent_calls WHERE subagent_calls.session_id = l.session_id ORDER BY created_at DESC, rowid DESC LIMIT 1)
LEFT JOIN subagent_calls p ON p.rowid = (
    SELECT rowid FROM subagent_calls WHERE subagent_calls.session_id = l.session_id ORDER BY created_at DESC, rowid DESC LIMIT 1 OFFSET 1)
WHERE l.chief_session_id = sqlc.arg(chief_session_id)
    AND (l.closed_at IS NULL OR (CAST(sqlc.arg(include_closed) AS INTEGER) = 1 AND l.closed_at >= CAST(sqlc.arg(closed_since) AS INTEGER)))
    AND (CAST(sqlc.arg(session_id) AS TEXT) = '' OR l.session_id = sqlc.arg(session_id))
ORDER BY l.created_at, l.rowid;

-- name: CreateQuestion :execresult
INSERT INTO lead_questions (lead_session_id, chief_session_id, body, created_at, updated_at)
SELECT session_id, chief_session_id, sqlc.arg(body), sqlc.arg(created_at), sqlc.arg(created_at) FROM leads WHERE session_id = sqlc.arg(lead_session_id);

-- name: LastQuestionID :one
SELECT CAST(COALESCE(MAX(id), 0) AS INTEGER) FROM lead_questions WHERE lead_session_id = ?;

-- name: GetQuestion :one
SELECT
    q.id, q.lead_session_id, q.chief_session_id, q.body, q.state, q.proposal, q.answer, q.dismissal,
    q.answer_sent_at, q.wake_held_at, q.wake_held_reason, q.created_at, q.resolved_at, q.notified_at,
    q.chief_verdict, q.chief_reason, q.updated_at,
    CAST(COALESCE(sa.handle, '') AS TEXT) AS handle,
    CAST(COALESCE(s.title, '') AS TEXT) AS lead_title,
    CAST(COALESCE(l.command, '') AS TEXT) AS command,
    CAST(COALESCE(l.interactive, 0) AS INTEGER) AS interactive
FROM lead_questions q
LEFT JOIN subagents sa ON sa.session_id = q.lead_session_id
LEFT JOIN sessions s ON s.id = q.lead_session_id
LEFT JOIN leads l ON l.session_id = q.lead_session_id
WHERE q.id = ?;

-- name: ListUndeliveredQuestions :many
SELECT
    q.id, q.lead_session_id, q.chief_session_id, q.body, q.state, q.proposal, q.answer, q.dismissal,
    q.answer_sent_at, q.wake_held_at, q.wake_held_reason, q.created_at, q.resolved_at, q.notified_at,
    q.chief_verdict, q.chief_reason, q.updated_at,
    CAST(COALESCE(sa.handle, '') AS TEXT) AS handle,
    CAST(COALESCE(s.title, '') AS TEXT) AS lead_title,
    CAST(COALESCE(l.command, '') AS TEXT) AS command,
    CAST(COALESCE(l.interactive, 0) AS INTEGER) AS interactive
FROM lead_questions q
LEFT JOIN subagents sa ON sa.session_id = q.lead_session_id
LEFT JOIN sessions s ON s.id = q.lead_session_id
LEFT JOIN leads l ON l.session_id = q.lead_session_id
WHERE q.chief_session_id = ? AND q.notified_at IS NULL
ORDER BY q.id;

-- name: ListOpenQuestions :many
SELECT
    q.id, q.lead_session_id, q.chief_session_id, q.body, q.state, q.proposal, q.answer, q.dismissal,
    q.answer_sent_at, q.wake_held_at, q.wake_held_reason, q.created_at, q.resolved_at, q.notified_at,
    q.chief_verdict, q.chief_reason, q.updated_at,
    CAST(COALESCE(sa.handle, '') AS TEXT) AS handle,
    CAST(COALESCE(s.title, '') AS TEXT) AS lead_title,
    CAST(COALESCE(l.command, '') AS TEXT) AS command,
    CAST(COALESCE(l.interactive, 0) AS INTEGER) AS interactive
FROM lead_questions q
LEFT JOIN subagents sa ON sa.session_id = q.lead_session_id
LEFT JOIN sessions s ON s.id = q.lead_session_id
LEFT JOIN leads l ON l.session_id = q.lead_session_id
WHERE q.chief_session_id = ? AND q.state IN ('open', 'proposed')
ORDER BY q.id;

-- name: ListInFlightAnswers :many
SELECT
    q.id, q.lead_session_id, q.chief_session_id, q.body, q.state, q.proposal, q.answer, q.dismissal,
    q.answer_sent_at, q.wake_held_at, q.wake_held_reason, q.created_at, q.resolved_at, q.notified_at,
    q.chief_verdict, q.chief_reason, q.updated_at,
    CAST(COALESCE(sa.handle, '') AS TEXT) AS handle,
    CAST(COALESCE(s.title, '') AS TEXT) AS lead_title,
    CAST(COALESCE(l.command, '') AS TEXT) AS command,
    CAST(COALESCE(l.interactive, 0) AS INTEGER) AS interactive
FROM lead_questions q
LEFT JOIN subagents sa ON sa.session_id = q.lead_session_id
LEFT JOIN sessions s ON s.id = q.lead_session_id
LEFT JOIN leads l ON l.session_id = q.lead_session_id
WHERE q.chief_session_id = ? AND q.answer_sent_at IS NOT NULL AND q.state IN ('open', 'proposed')
ORDER BY q.id;

-- name: ListQuestions :many
SELECT
    q.id, q.lead_session_id, q.chief_session_id, q.body, q.state, q.proposal, q.answer, q.dismissal,
    q.answer_sent_at, q.wake_held_at, q.wake_held_reason, q.created_at, q.resolved_at, q.notified_at,
    q.chief_verdict, q.chief_reason, q.updated_at,
    CAST(COALESCE(sa.handle, '') AS TEXT) AS handle,
    CAST(COALESCE(s.title, '') AS TEXT) AS lead_title,
    CAST(COALESCE(l.command, '') AS TEXT) AS command,
    CAST(COALESCE(l.interactive, 0) AS INTEGER) AS interactive
FROM lead_questions q
LEFT JOIN subagents sa ON sa.session_id = q.lead_session_id
LEFT JOIN sessions s ON s.id = q.lead_session_id
LEFT JOIN leads l ON l.session_id = q.lead_session_id
WHERE (CAST(sqlc.arg(chief_session_id) AS TEXT) = '' OR q.chief_session_id = sqlc.arg(chief_session_id))
    AND (CAST(sqlc.arg(state) AS TEXT) = '' OR q.state = sqlc.arg(state))
    AND (CAST(sqlc.arg(chief_verdict) AS TEXT) = '' OR q.chief_verdict = sqlc.arg(chief_verdict))
    AND q.created_at >= sqlc.arg(since)
ORDER BY q.created_at DESC, q.id DESC
LIMIT sqlc.arg(max_rows);

-- name: ClaimQuestionNotice :execrows
UPDATE lead_questions SET notified_at = sqlc.arg(notified_at) WHERE id = sqlc.arg(id) AND notified_at IS NULL;

-- name: ProposeAnswer :execrows
UPDATE lead_questions SET state = 'proposed', proposal = sqlc.arg(proposal),
    updated_at = MAX(updated_at + 1, sqlc.arg(updated_at)),
    chief_verdict = CASE WHEN chief_verdict = '' THEN 'proposed' ELSE chief_verdict END,
    chief_reason = CASE WHEN chief_verdict = '' THEN sqlc.arg(chief_reason) ELSE chief_reason END
WHERE id = sqlc.arg(id) AND state IN ('open', 'proposed') AND answer_sent_at IS NULL;

-- name: BeginAnswer :execrows
-- An empty chief_verdict is a person's answer, which leaves the chief's
-- verdict alone; otherwise only the chief's first action sets it.
UPDATE lead_questions SET answer = sqlc.arg(answer), dismissal = sqlc.arg(dismissal), answer_sent_at = sqlc.arg(answer_sent_at),
    updated_at = MAX(updated_at + 1, sqlc.arg(answer_sent_at)),
    chief_verdict = CASE WHEN chief_verdict = '' THEN sqlc.arg(chief_verdict) ELSE chief_verdict END,
    chief_reason = CASE WHEN chief_verdict = '' AND sqlc.arg(chief_verdict) != '' THEN sqlc.arg(chief_reason) ELSE chief_reason END
WHERE id = sqlc.arg(id) AND state IN ('open', 'proposed') AND answer_sent_at IS NULL;

-- name: MarkQuestionRead :exec
UPDATE lead_questions SET state = CASE WHEN dismissal = 1 THEN 'dismissed' ELSE 'answered' END, resolved_at = sqlc.arg(resolved_at),
    updated_at = MAX(updated_at + 1, sqlc.arg(resolved_at))
WHERE id = sqlc.arg(id) AND state IN ('open', 'proposed') AND answer_sent_at = sqlc.arg(answer_sent_at);

-- name: ReturnAnswer :execrows
-- A returned answer or dismissal didn't settle the question, so its
-- verdict goes with it; a proposal stays the chief's first action.
UPDATE lead_questions SET answer = '', dismissal = 0, answer_sent_at = NULL,
    updated_at = MAX(updated_at + 1, sqlc.arg(updated_at)),
    chief_reason = CASE WHEN chief_verdict IN ('answered', 'dismissed') THEN '' ELSE chief_reason END,
    chief_verdict = CASE WHEN chief_verdict IN ('answered', 'dismissed') THEN '' ELSE chief_verdict END
WHERE id = sqlc.arg(id) AND state IN ('open', 'proposed') AND answer_sent_at = sqlc.arg(answer_sent_at);

-- name: HoldQuestionWake :execrows
-- The first hold keeps its time; a later one with another reason replaces
-- the reason, so the question shows what holds it now.
UPDATE lead_questions SET wake_held_at = COALESCE(wake_held_at, sqlc.arg(wake_held_at)),
    wake_held_reason = sqlc.arg(wake_held_reason),
    updated_at = MAX(updated_at + 1, sqlc.arg(wake_held_at))
WHERE id = sqlc.arg(id) AND (wake_held_at IS NULL OR wake_held_reason != sqlc.arg(wake_held_reason));

-- name: CreateChiefAsk :execresult
INSERT INTO lead_questions (lead_session_id, chief_session_id, body, state, proposal, created_at, updated_at, notified_at)
SELECT sessions.id, sessions.id, sqlc.arg(body),
    CASE WHEN sqlc.arg(proposal) = '' THEN 'open' ELSE 'proposed' END, sqlc.arg(proposal),
    sqlc.arg(created_at), sqlc.arg(created_at), sqlc.arg(created_at)
FROM sessions WHERE sessions.id = sqlc.arg(chief_session_id);

-- name: ResolveChiefAsk :execrows
UPDATE lead_questions SET state = sqlc.arg(state), answer = sqlc.arg(answer), dismissal = sqlc.arg(dismissal),
    resolved_at = sqlc.arg(resolved_at), updated_at = MAX(updated_at + 1, sqlc.arg(resolved_at))
WHERE id = sqlc.arg(id) AND lead_session_id = chief_session_id AND state IN ('open', 'proposed');

-- name: ListLeadQuestions :many
SELECT
    q.id, q.lead_session_id, q.chief_session_id, q.body, q.state, q.proposal, q.answer, q.dismissal,
    q.answer_sent_at, q.wake_held_at, q.wake_held_reason, q.created_at, q.resolved_at, q.notified_at,
    q.chief_verdict, q.chief_reason, q.updated_at,
    CAST(COALESCE(sa.handle, '') AS TEXT) AS handle,
    CAST(COALESCE(s.title, '') AS TEXT) AS lead_title,
    CAST(COALESCE(l.command, '') AS TEXT) AS command,
    CAST(COALESCE(l.interactive, 0) AS INTEGER) AS interactive
FROM lead_questions q
LEFT JOIN subagents sa ON sa.session_id = q.lead_session_id
LEFT JOIN sessions s ON s.id = q.lead_session_id
LEFT JOIN leads l ON l.session_id = q.lead_session_id
WHERE q.lead_session_id = ?
ORDER BY q.created_at, q.id;
