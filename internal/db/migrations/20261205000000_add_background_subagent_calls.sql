-- +goose Up
-- +goose StatementBegin
-- Whether the task call ran in the background. Foreground rows leave the
-- columns below empty.
ALTER TABLE subagent_calls ADD COLUMN background INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd
-- +goose StatementBegin
-- running, completed, failed, cancelled or interrupted.
ALTER TABLE subagent_calls ADD COLUMN state TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
-- The Anvil process running the call, and its pid, so liveness doesn't
-- depend on the instance row surviving.
ALTER TABLE subagent_calls ADD COLUMN instance_id TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls ADD COLUMN pid INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd
-- +goose StatementBegin
-- That process's start token (jobstore.StartToken), so a later process
-- given the same pid doesn't pass for it; 0 when unknown.
ALTER TABLE subagent_calls ADD COLUMN instance_start_token INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd
-- +goose StatementBegin
-- The notice text for the parent, written when the call ends.
ALTER TABLE subagent_calls ADD COLUMN result TEXT NOT NULL DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
-- Unix seconds when the notice reached the parent; null until then.
ALTER TABLE subagent_calls ADD COLUMN notified_at INTEGER;
-- +goose StatementEnd
-- +goose StatementBegin
-- The instance's process start token (jobstore.StartToken), so a later
-- process given the same pid doesn't pass for it; 0 when unknown.
ALTER TABLE anvil_instances ADD COLUMN start_token INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd
-- +goose StatementBegin
-- Recovery lists undelivered background calls on every heartbeat.
CREATE INDEX IF NOT EXISTS idx_subagent_calls_undelivered ON subagent_calls (created_at) WHERE background = 1 AND notified_at IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_subagent_calls_undelivered;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE anvil_instances DROP COLUMN start_token;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN notified_at;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN result;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN instance_start_token;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN pid;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN instance_id;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN state;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE subagent_calls DROP COLUMN background;
-- +goose StatementEnd
