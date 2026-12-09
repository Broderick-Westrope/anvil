-- +goose Up
-- +goose StatementBegin
-- The tool message holding the result of the call that started the job,
-- so its notice goes only to branches whose path holds it; '' when not
-- recorded.
ALTER TABLE subagent_calls ADD COLUMN start_message_id TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE background_jobs ADD COLUMN start_message_id TEXT NOT NULL DEFAULT '';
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
ALTER TABLE background_jobs DROP COLUMN start_message_id;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN start_message_id;
-- +goose StatementEnd
