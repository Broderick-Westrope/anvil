-- name: InsertStepUsage :exec
INSERT INTO step_usage (
    id, session_id, parent_session_id, working_dir, message_id, agent, kind,
    depth, run_id, step_index, attempt, provider, provider_type, model,
    request_started_at, response_finished_at, retry_count, finish_reason,
    input_tokens, cache_read_tokens, cache_write_tokens, output_tokens,
    reasoning_tokens, estimated, raw_usage,
    price_input, price_output, price_cache_read, price_cache_write, flat_rate,
    cache_policy, message_count, system_count, tool_count,
    tools_hash, system_hash, history_hash, history_prefix_match,
    fingerprint_error
) VALUES (
    ?, ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?, ?, ?,
    ?, ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?, ?, ?, ?,
    ?
);

-- name: DeleteStepUsageBefore :exec
DELETE FROM step_usage WHERE response_finished_at < ?;

-- name: UsageByChiefAndLead :many
-- List cost of the steps that finished in [from_ms, to_ms), attributed to
-- a chief and, for a lead's session or any session under it, that lead;
-- lead_session_id is empty for the chief's own session and the non-lead
-- sessions under it. Old chiefs are found through their leads. Flat-rate
-- and estimated steps cost nothing, as in agent.usageCost.
WITH RECURSIVE chiefs AS (
    SELECT leads.chief_session_id AS id FROM leads
    UNION
    SELECT chief_session.session_id AS id FROM chief_session
),
tree AS (
    SELECT chiefs.id AS session_id, chiefs.id AS chief_session_id, '' AS lead_session_id FROM chiefs
    WHERE CAST(sqlc.arg(chief_session_id) AS TEXT) = '' OR chiefs.id = sqlc.arg(chief_session_id)
    UNION ALL
    SELECT leads.session_id, leads.chief_session_id, leads.session_id FROM leads
    WHERE CAST(sqlc.arg(chief_session_id) AS TEXT) = '' OR leads.chief_session_id = sqlc.arg(chief_session_id)
    UNION ALL
    SELECT s.id, t.chief_session_id, t.lead_session_id
    FROM sessions s
    JOIN tree t ON s.parent_session_id = t.session_id
    WHERE NOT EXISTS (SELECT 1 FROM leads WHERE leads.session_id = s.id)
)
SELECT
    g.chief_session_id,
    g.lead_session_id,
    g.cost,
    -- Named here, closed leads included, so a client needn't list them.
    CAST(COALESCE(sa.handle, '') AS TEXT) AS lead_handle,
    CAST(COALESCE(NULLIF(l.label, ''), s.title, '') AS TEXT) AS lead_label
FROM (
    SELECT
        t.chief_session_id,
        CAST(t.lead_session_id AS TEXT) AS lead_session_id,
        CAST(SUM(CASE WHEN u.flat_rate = 1 OR u.estimated = 1 THEN 0 ELSE
            (u.input_tokens * u.price_input + u.output_tokens * u.price_output
             + u.cache_read_tokens * u.price_cache_read + u.cache_write_tokens * u.price_cache_write) / 1e6
        END) AS REAL) AS cost
    FROM step_usage u
    JOIN tree t ON t.session_id = u.session_id
    WHERE u.response_finished_at >= sqlc.arg(from_ms) AND u.response_finished_at < sqlc.arg(to_ms)
    GROUP BY t.chief_session_id, t.lead_session_id
) g
LEFT JOIN leads l ON l.session_id = g.lead_session_id
LEFT JOIN subagents sa ON sa.session_id = g.lead_session_id
LEFT JOIN sessions s ON s.id = g.lead_session_id
ORDER BY g.chief_session_id, g.lead_session_id;
