-- +goose Up
-- See 20261217000000 for why a plain ADD COLUMN is safe here.
-- +goose StatementBegin
-- Why the question's last wake was held (wake budget, paused queue, draft
-- or restart), so a held question says what it waits on; empty until a
-- wake is held.
ALTER TABLE lead_questions ADD COLUMN wake_held_reason TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE lead_questions DROP COLUMN wake_held_reason;
-- +goose StatementEnd
