-- Usage and friction metrics for the ui-ideas skill.
-- Run read-only against Anvil's database; :days is the window:
--   sqlite3 -readonly <data-dir>/anvil.db -cmd '.parameter set :days 60' \
--     -cmd ".parameter set :home $HOME" < queries.sql
-- Output is one `metric|value` row per line. Timestamps are Unix seconds
-- everywhere except background_jobs (milliseconds).

.mode list
.headers off

-- Top-level sessions started by a person: not subagents, not headless runs
-- (benchmarks, reviews, wraps, health checks), which can be most rows.
-- Nothing in the schema marks a headless run, so isess excludes them by
-- title, working directory and opening text. The patterns below fit one
-- setup; check them against yours (SKILL.md, step 1).
CREATE TEMP TABLE firsttext AS
SELECT m.session_id AS sid,
       (SELECT json_extract(j.value, '$.data.text') FROM json_each(m.parts) j
         WHERE json_extract(j.value, '$.type') = 'text' LIMIT 1) AS tx
FROM messages m
WHERE m.role = 'user' AND m.message_type = 'message'
  AND m.created_at = (SELECT min(created_at) FROM messages
                       WHERE session_id = m.session_id AND role = 'user' AND message_type = 'message');

CREATE TEMP TABLE isess AS
SELECT s.* FROM sessions s JOIN firsttext f ON f.sid = s.id
WHERE (s.parent_session_id IS NULL OR s.parent_session_id = '')
  AND s.id NOT LIKE '%$$%'
  AND s.created_at >= strftime('%s', 'now', '-' || :days || ' days')
  AND s.title != 'Untitled Session'
  AND s.working_dir NOT LIKE '/tmp%' AND s.working_dir NOT LIKE '/private%'
  AND s.working_dir NOT LIKE '/var%' AND s.working_dir NOT LIKE '%/bench%'
  AND s.working_dir NOT LIKE '%hub/state%' AND s.working_dir NOT LIKE '%/review%'
  AND f.tx IS NOT NULL
  AND f.tx NOT LIKE 'You are%' AND f.tx NOT LIKE '# Code review%'
  AND f.tx NOT LIKE 'Copy the findings%' AND f.tx NOT LIKE 'Call the%'
  AND f.tx NOT LIKE 'This session has ended%' AND f.tx NOT LIKE '<command_expansion%';

-- Every prompt sent in those sessions. A slash command arrives as a
-- <command_expansion command="/name args"> part: cmd keeps "/name args" and
-- tx drops the expansion. Loaded skill bodies and harness-injected text
-- (resume notices, unattended wrap turns) are dropped too, so tx is what
-- was typed.
CREATE TEMP TABLE prompts AS
WITH parts AS (
  SELECT m.id, m.session_id AS sid, m.created_at AS t,
         json_extract(j.value, '$.type') AS ty, json_extract(j.value, '$.data.text') AS x
  FROM messages m JOIN isess s ON s.id = m.session_id, json_each(m.parts) j
  WHERE m.role = 'user' AND m.message_type = 'message')
SELECT id, sid, t,
  max(CASE WHEN ty = 'text' AND x LIKE '<command_expansion command="%'
      THEN substr(x, 29, instr(substr(x, 29), '"') - 1) END) AS cmd,
  trim(coalesce(group_concat(CASE WHEN ty = 'text'
      AND x NOT LIKE '<command_expansion%' AND x NOT LIKE '<skill_content%'
      AND x NOT LIKE '<workflow_turn%' AND x NOT LIKE 'The previous session was interrupted%'
      AND x NOT LIKE 'This session has ended%' THEN x END, ' '), '')) AS tx,
  sum(ty IN ('image', 'binary')) AS images
FROM parts GROUP BY id;

CREATE TEMP TABLE persession AS
SELECT s.id, s.message_count AS msgs, s.cost AS cost, s.working_dir AS wd,
       (SELECT count(*) FROM prompts p WHERE p.sid = s.id) AS nprompts,
       (SELECT max(t) - min(t) FROM prompts p WHERE p.sid = s.id) AS span,
       (SELECT count(DISTINCT date(t, 'unixepoch', 'localtime')) FROM prompts p WHERE p.sid = s.id) AS days
FROM isess s;

-- shape
SELECT 'sessions', count(*) FROM isess;
SELECT 'prompts', count(*) FROM prompts;

WITH d AS (SELECT date(created_at, 'unixepoch', 'localtime') AS day, count(*) AS v FROM isess GROUP BY 1),
     r AS (SELECT v, row_number() OVER (ORDER BY v) AS rn, count(*) OVER () AS n FROM d)
SELECT 'sessions_per_day_p50', v FROM r WHERE rn = (n + 1) / 2
UNION ALL SELECT 'sessions_per_day_p90', v FROM r WHERE rn = max(1, cast(n * 0.9 AS int));

WITH r AS (SELECT msgs AS v, row_number() OVER (ORDER BY msgs) AS rn, count(*) OVER () AS n FROM persession)
SELECT 'messages_per_session_p50', v FROM r WHERE rn = (n + 1) / 2
UNION ALL SELECT 'messages_per_session_p90', v FROM r WHERE rn = max(1, cast(n * 0.9 AS int))
UNION ALL SELECT 'messages_per_session_max', max(v) FROM r;

WITH r AS (SELECT nprompts AS v, row_number() OVER (ORDER BY nprompts) AS rn, count(*) OVER () AS n FROM persession)
SELECT 'prompts_per_session_p50', v FROM r WHERE rn = (n + 1) / 2
UNION ALL SELECT 'prompts_per_session_p90', v FROM r WHERE rn = max(1, cast(n * 0.9 AS int));

WITH r AS (SELECT span AS v, row_number() OVER (ORDER BY span) AS rn, count(*) OVER () AS n FROM persession)
SELECT 'span_minutes_p50', v / 60 FROM r WHERE rn = (n + 1) / 2
UNION ALL SELECT 'span_hours_p90', round(v / 3600.0, 1) FROM r WHERE rn = max(1, cast(n * 0.9 AS int));

SELECT 'share_span_over_1h_pct', round(100.0 * avg(span > 3600), 1) FROM persession;
SELECT 'share_prompts_on_2plus_days_pct', round(100.0 * avg(days >= 2), 1) FROM persession;
SELECT 'resumed_after_1day_plus', count(DISTINCT a.sid) FROM prompts a
  WHERE (SELECT min(b.t) FROM prompts b WHERE b.sid = a.sid AND b.t > a.t) - a.t >= 86400;

-- Most sessions given a prompt within one clock hour, per day.
WITH h AS (SELECT date(t, 'unixepoch', 'localtime') AS day, strftime('%H', t, 'unixepoch', 'localtime') AS hr,
                  count(DISTINCT sid) AS v FROM prompts GROUP BY 1, 2),
     d AS (SELECT day, max(v) AS v FROM h GROUP BY day),
     r AS (SELECT v, row_number() OVER (ORDER BY v) AS rn, count(*) OVER () AS n FROM d)
SELECT 'peak_sessions_in_an_hour_p50', v FROM r WHERE rn = (n + 1) / 2
UNION ALL SELECT 'peak_sessions_in_an_hour_p90', v FROM r WHERE rn = max(1, cast(n * 0.9 AS int));

WITH r AS (SELECT cost AS v, row_number() OVER (ORDER BY cost) AS rn, count(*) OVER () AS n FROM persession)
SELECT 'cost_per_session_p50', round(v, 2) FROM r WHERE rn = (n + 1) / 2
UNION ALL SELECT 'cost_per_session_p90', round(v, 2) FROM r WHERE rn = max(1, cast(n * 0.9 AS int));

SELECT 'workdir ' || replace(wd, :home, '~'), count(*) FROM persession GROUP BY wd ORDER BY 2 DESC LIMIT 12;

-- turns
WITH f AS (SELECT json_extract(j.value, '$.data.reason') AS reason
           FROM messages m JOIN isess s ON s.id = m.session_id, json_each(m.parts) j
           WHERE m.role = 'assistant' AND json_extract(j.value, '$.type') = 'finish')
SELECT 'turn_end_' || reason, count(*) FROM f GROUP BY reason;

-- subagents and jobs
SELECT 'subagent_calls', count(*) FROM subagent_calls c JOIN subagents sa ON sa.session_id = c.session_id JOIN isess s ON s.id = sa.parent_session_id;
SELECT 'subagent_' || sa.agent_type, count(*) FROM subagents sa JOIN isess s ON s.id = sa.parent_session_id GROUP BY sa.agent_type;
SELECT 'sessions_with_background_jobs', count(DISTINCT b.session_id) FROM background_jobs b JOIN isess s ON s.id = b.session_id;
SELECT 'pinned_sessions', count(*) FROM isess WHERE pinned = 1;
SELECT 'branch_summaries', count(*) FROM messages m JOIN isess s ON s.id = m.session_id WHERE m.message_type = 'branch_summary';

-- permissions (all sessions: the dialog is shared)
SELECT 'permission_by_' || decided_by, count(*) FROM permission_decisions
  WHERE created_at >= strftime('%s', 'now', '-' || :days || ' days') GROUP BY decided_by;

-- friction: prompts that ask in words what the screen should have shown.
-- GLOB treats ? as a wildcard, so a literal question mark is [?].
-- Only short typed prompts count, so pasted logs and long briefs don't match.
CREATE TEMP TABLE asks AS SELECT lower(tx) AS lx FROM prompts WHERE length(tx) BETWEEN 1 AND 300;
SELECT 'prompts_typed', count(*) FROM prompts WHERE cmd IS NULL AND tx != '';
SELECT 'prompts_short_under_40_chars', count(*) FROM prompts WHERE cmd IS NULL AND length(tx) BETWEEN 1 AND 39;
SELECT 'prompts_with_images', count(*) FROM prompts WHERE images > 0;
SELECT 'ask_stuck', count(*) FROM asks WHERE lx GLOB '*stuck[?]*' OR lx GLOB '*is it stuck*' OR lx GLOB '*are you stuck*' OR lx GLOB '*is it hanging*' OR lx GLOB '* hanging[?]*' OR lx GLOB '*taking too long*' OR lx GLOB '*taking so long*' OR lx GLOB '*still running[?]*' OR lx GLOB '* hung[?]*' OR lx GLOB '*why is this taking*';
SELECT 'ask_continue', count(*) FROM asks WHERE trim(lx, ' .!') IN ('continue', 'keep going', 'go on', 'resume', 'carry on', 'please continue');
SELECT 'ask_recap', count(*) FROM asks WHERE lx GLOB '*where were we*' OR lx GLOB '*where was i*' OR lx GLOB '*where i was up to*' OR lx GLOB '*what were we*' OR lx GLOB '*remind me what we*' OR lx GLOB '*remind me where*' OR lx GLOB '*what this chat was about*' OR lx GLOB '*i forget what*' OR lx GLOB '*catch me up*' OR lx GLOB '*tldr*' OR lx GLOB '*tl;dr*' OR lx GLOB '*what''s remaining*' OR lx GLOB '*whats remaining*' OR lx GLOB '*what''s left*' OR lx GLOB '*whats left*' OR lx GLOB '*summari?e this chat*';
SELECT 'ask_link', count(*) FROM asks WHERE lx GLOB '*link*' AND (lx GLOB '*give me*' OR lx GLOB '*send me*' OR lx GLOB '*what''s the*' OR lx GLOB '*whats the*' OR lx GLOB '*remind me*' OR lx GLOB '*where*') OR lx GLOB '*their url*' OR lx GLOB '*the url[?]*' OR lx GLOB '*permalink*';
SELECT 'ask_status', count(*) FROM asks WHERE lx GLOB '*what''s the status*' OR lx GLOB '*whats the status*' OR lx GLOB '*status update*' OR (length(lx) < 40 AND lx GLOB '*status[?]*');
SELECT 'ask_land', count(*) FROM asks WHERE lx GLOB 'land*' OR lx GLOB '*land it*' OR lx GLOB 'merge' OR lx GLOB 'merge[ ,.]*' OR lx GLOB '*merge it*' OR lx GLOB '*merge and clean*';
SELECT 'ask_raise_pr', count(*) FROM asks WHERE lx GLOB '*raise a pr*' OR lx GLOB '*open a pr*' OR lx GLOB '*create a pr*' OR lx GLOB '*raise pr*' OR lx GLOB '*make a pr*';
SELECT 'ask_watch_ci', count(*) FROM asks WHERE lx GLOB '*watch ci*' OR lx GLOB '*get it green*' OR lx GLOB '*ci green*' OR lx GLOB '*ci is green*' OR lx GLOB '*ci pass*';
SELECT 'ask_record_in_docs', count(*) FROM prompts WHERE lower(tx) GLOB 'ensure all*record*';
SELECT 'cmd_' || substr(cmd, 2, CASE WHEN instr(cmd, ' ') > 0 THEN instr(cmd, ' ') - 2 ELSE length(cmd) END), count(*)
  FROM prompts WHERE cmd IS NOT NULL GROUP BY 1 HAVING count(*) >= 5 ORDER BY 2 DESC;
