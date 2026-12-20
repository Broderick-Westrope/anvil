-- +goose Up
-- +goose StatementBegin
-- The lead list reads each lead's latest question time.
CREATE INDEX IF NOT EXISTS idx_lead_questions_lead_created ON lead_questions (lead_session_id, created_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_lead_questions_lead_created;
-- +goose StatementEnd
