-- +goose Up
-- +goose StatementBegin
-- A turn a restart's drain stopped, so the process after the restart
-- resumes it. instance_id, pid and start_token name the process that
-- stopped it, as anvil_instances judges liveness. call_id is set for a
-- task call's child turn. deferred_calls is a JSON array. created_at is
-- Unix milliseconds.
CREATE TABLE IF NOT EXISTS resume_markers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    instance_id TEXT NOT NULL,
    pid INTEGER NOT NULL,
    start_token INTEGER NOT NULL DEFAULT 0,
    session_id TEXT NOT NULL,
    turn_id TEXT NOT NULL DEFAULT '',
    assistant_message_id TEXT NOT NULL DEFAULT '',
    leaf_message_id TEXT NOT NULL DEFAULT '',
    call_id TEXT NOT NULL DEFAULT '',
    last_step_finished INTEGER NOT NULL DEFAULT 1,
    due_to_compact INTEGER NOT NULL DEFAULT 0,
    deferred_calls TEXT NOT NULL DEFAULT '[]',
    agent_type TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    wake INTEGER NOT NULL DEFAULT 0,
    harness_prompt INTEGER NOT NULL DEFAULT 0,
    user_turn INTEGER NOT NULL DEFAULT 0,
    unwatched INTEGER NOT NULL DEFAULT 0,
    continues_user_turn INTEGER NOT NULL DEFAULT 0,
    close_lead INTEGER NOT NULL DEFAULT 0,
    last_question INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_resume_markers_instance ON resume_markers (instance_id);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_resume_markers_call ON resume_markers (call_id);
-- +goose StatementEnd
-- +goose StatementBegin
-- What a restart carries across the exec besides markers, one row per
-- item in the order it was carried: a session's queued prompt, steers
-- handed back to the human, or a session's permission grants. kind is
-- prompt, steers or grants; payload is its JSON. attempts counts tries to
-- restore it, so one that keeps failing is dropped rather than retried
-- forever. created_at is Unix milliseconds.
CREATE TABLE IF NOT EXISTS restart_carry (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    instance_id TEXT NOT NULL,
    pid INTEGER NOT NULL,
    start_token INTEGER NOT NULL DEFAULT 0,
    session_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    payload TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_restart_carry_instance ON restart_carry (instance_id, kind, id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_restart_carry_instance;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS restart_carry;
-- +goose StatementEnd
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_resume_markers_call;
-- +goose StatementEnd
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_resume_markers_instance;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS resume_markers;
-- +goose StatementEnd
