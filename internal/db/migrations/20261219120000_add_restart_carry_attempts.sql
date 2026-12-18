-- +goose Up
-- No other migration adds this column, so a plain ADD COLUMN is safe
-- (docs/adr/0013-apply-missing-migrations.md).
-- +goose StatementBegin
-- How many times a process has tried to restore a carried item, so one
-- that keeps failing is dropped rather than retried forever.
ALTER TABLE restart_carry ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE restart_carry DROP COLUMN attempts;
-- +goose StatementEnd
