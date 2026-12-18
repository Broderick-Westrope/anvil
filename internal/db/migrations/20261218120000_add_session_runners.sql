-- +goose Up
-- +goose StatementBegin
-- The Anvil process running each session, so a session runs in at most
-- one process: a process claims its row when it admits the session's work
-- and deletes it once the session's queue empties. A row whose process
-- has exited (pid and start_token, as anvil_instances judges it) can be
-- taken over. claimed_at is Unix milliseconds.
CREATE TABLE IF NOT EXISTS session_runners (
    session_id TEXT PRIMARY KEY,
    instance_id TEXT NOT NULL,
    pid INTEGER NOT NULL,
    start_token INTEGER NOT NULL DEFAULT 0,
    claimed_at INTEGER NOT NULL
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS session_runners;
-- +goose StatementEnd
