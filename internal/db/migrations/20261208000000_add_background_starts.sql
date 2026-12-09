-- +goose Up
-- +goose StatementBegin
-- Where a session's background call or job started: the tool message
-- holding the result of the call that started it, so its notice goes only
-- to branches whose path holds it. source_id is the task call's ID or the
-- shell job's ID. A row belongs to the session that recorded it, so a job
-- handed to another session has no start there.
CREATE TABLE IF NOT EXISTS background_starts (
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    source_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    PRIMARY KEY (session_id, source_id)
);
-- +goose StatementEnd
-- +goose StatementBegin
-- Navigation reads every job_event message of a session to find results
-- another branch received.
CREATE INDEX IF NOT EXISTS idx_messages_session_type_created_at ON messages (session_id, message_type, created_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_messages_session_type_created_at;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS background_starts;
-- +goose StatementEnd
