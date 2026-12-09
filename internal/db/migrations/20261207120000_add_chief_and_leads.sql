-- +goose Up
-- Every time in these tables is Unix milliseconds, unlike the older tables
-- (subagent_calls among them), which store seconds.
-- +goose StatementBegin
-- The session marked as the chief of staff. One row at most; only the
-- process holding the chief lease (locks/chief.lock) writes it.
CREATE TABLE IF NOT EXISTS chief_session (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    updated_at INTEGER NOT NULL       -- Unix milliseconds.
);
-- +goose StatementEnd
-- +goose StatementBegin
-- A lead: a background child of the chief that owns one piece of work.
-- Its handle and parent are in subagents, its phrase in the session title.
CREATE TABLE IF NOT EXISTS leads (
    session_id TEXT PRIMARY KEY REFERENCES sessions (id) ON DELETE CASCADE,
    chief_session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    -- The slash command the lead was started on (SlashName), its raw
    -- arguments and its COMMAND.md location; empty when started on a brief.
    command TEXT NOT NULL DEFAULT '',
    arguments TEXT NOT NULL DEFAULT '',
    command_location TEXT NOT NULL DEFAULT '',
    -- Whether that command is marked interactive: its questions go to the
    -- user unanswered.
    interactive INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,      -- Unix milliseconds.
    closed_at INTEGER,                -- Null while the lead is open.
    viewed_at INTEGER                 -- When the user last viewed it.
);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_leads_chief ON leads (chief_session_id) WHERE closed_at IS NULL;
-- +goose StatementEnd
-- +goose StatementBegin
-- A question a lead asked the chief with ask_chief.
CREATE TABLE IF NOT EXISTS lead_questions (
    id INTEGER PRIMARY KEY AUTOINCREMENT, -- Shown as q<id>.
    lead_session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    chief_session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    body TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'open', -- open, proposed, answered, dismissed.
    proposal TEXT NOT NULL DEFAULT '',
    -- The answer in flight to the lead, and when it was sent; cleared when
    -- the follow-up comes back unread.
    answer TEXT NOT NULL DEFAULT '',
    answer_sent_at INTEGER,
    -- Whether the answer in flight dismisses the question: once the lead
    -- reads it, the question is dismissed rather than answered.
    dismissal INTEGER NOT NULL DEFAULT 0,
    -- When a wake with this question pending was refused.
    wake_held_at INTEGER,
    created_at INTEGER NOT NULL,      -- Unix milliseconds.
    resolved_at INTEGER,
    -- When the question notice reached the chief; null until then.
    notified_at INTEGER
);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_lead_questions_lead ON lead_questions (lead_session_id, state);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_lead_questions_undelivered ON lead_questions (chief_session_id) WHERE notified_at IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS lead_questions;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS leads;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS chief_session;
-- +goose StatementEnd
