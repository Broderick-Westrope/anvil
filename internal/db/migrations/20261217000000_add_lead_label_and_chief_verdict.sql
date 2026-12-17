-- +goose Up
-- SQLite has no ADD COLUMN IF NOT EXISTS. goose's version row, read under
-- the migration lock (db.migrationLock), keeps each statement to one run per
-- database, and no other migration adds these columns, so applying this
-- one out of order (ADR 0013) is safe.
-- +goose StatementBegin
-- Free text the chief set when it started the lead; empty for leads from
-- before the column, which show their session's title instead.
ALTER TABLE leads ADD COLUMN label TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
-- The chief's first action on the question (answered, proposed or
-- dismissed), empty while it has taken none, and the reason it gave. Later
-- actions and a person's answer leave both alone; an answer or dismissal
-- returned unread clears them.
ALTER TABLE lead_questions ADD COLUMN chief_verdict TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE lead_questions ADD COLUMN chief_reason TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
-- The question ledger lists a chief's questions newest first.
CREATE INDEX IF NOT EXISTS idx_lead_questions_chief_created ON lead_questions (chief_session_id, created_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_lead_questions_chief_created;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE lead_questions DROP COLUMN chief_reason;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE lead_questions DROP COLUMN chief_verdict;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE leads DROP COLUMN label;
-- +goose StatementEnd
