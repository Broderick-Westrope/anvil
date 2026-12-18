-- +goose Up
-- See 20261217000000 for why a plain ADD COLUMN is safe here.
-- +goose StatementBegin
-- When the question last changed, Unix milliseconds. Every change sets it
-- to at least one more than before, so of two copies of a question the
-- one with the larger value is newer, even on a clock that steps back.
ALTER TABLE lead_questions ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE lead_questions SET updated_at = MAX(created_at, COALESCE(answer_sent_at, 0), COALESCE(resolved_at, 0));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE lead_questions DROP COLUMN updated_at;
-- +goose StatementEnd
