-- +goose Up
-- See 20261217000000 for why a plain ADD COLUMN is safe here.
-- +goose StatementBegin
-- What the user asked that led the chief to start the lead, as JSON (kind,
-- text, question, at, chief_message_id, via); NULL when that isn't known
-- for sure, and for leads from before the column.
ALTER TABLE leads ADD COLUMN asked TEXT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE leads DROP COLUMN asked;
-- +goose StatementEnd
