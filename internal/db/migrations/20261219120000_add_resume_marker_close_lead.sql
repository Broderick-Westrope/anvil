-- +goose Up
-- See 20261217000000 for why a plain ADD COLUMN is safe here.
-- +goose StatementBegin
ALTER TABLE resume_markers ADD COLUMN close_lead INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE resume_markers ADD COLUMN last_question INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE resume_markers DROP COLUMN last_question;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE resume_markers DROP COLUMN close_lead;
-- +goose StatementEnd
