package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestMigrations_RoundTrip(t *testing.T) {
	t.Parallel()

	require.NoError(t, initGoose())

	dbPath := filepath.Join(t.TempDir(), "anvil.db")
	conn, err := openDB(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	conn.SetMaxOpenConns(1)

	require.NoError(t, conn.PingContext(t.Context()))

	// Apply all migrations, roll back every recently added one (newest
	// first), then re-apply. Extend this list when adding migrations.
	recent := []int64{
		20261223120000, // add_lead_asked
		20261220130000, // add_lead_questions_lead_created
		20261220120000, // add_lead_question_wake_held_reason
		20261218130000, // add_restart_carry
		20261218120000, // add_session_runners
		20261217000001, // add_lead_question_updated_at
		20261217000000, // add_lead_label_and_chief_verdict
		20261208000000, // add_background_starts
		20261207120000, // add_chief_and_leads
		20261205000000, // add_background_subagent_calls
		20261019000000, // add_workflow_run_links
		20261018000000, // add_subagents
		20261014000000, // add_messages_session_role_index
		20261010000000, // add_workflows
		20261009000000, // add_step_usage
		20261003100001, // add_background_job_events
		20261003100000, // add_background_jobs
	}
	require.NoError(t, goose.Up(conn, "migrations"))
	for _, version := range recent {
		current, err := goose.GetDBVersion(conn)
		require.NoError(t, err)
		require.Equal(t, version, current)
		require.NoError(t, goose.Down(conn, "migrations"))
	}
	current, err := goose.GetDBVersion(conn)
	require.NoError(t, err)
	require.Less(t, current, recent[len(recent)-1])

	require.NoError(t, goose.Up(conn, "migrations"))
	latest, err := goose.GetDBVersion(conn)
	require.NoError(t, err)
	require.Equal(t, recent[0], latest)
}

func TestMigrations_RenameDecisionSourceToBouncer(t *testing.T) {
	t.Parallel()

	require.NoError(t, initGoose())

	conn, err := openDB(filepath.Join(t.TempDir(), "anvil.db"))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	conn.SetMaxOpenConns(1)

	const before, rename = 20260930000000, 20261003000000
	require.NoError(t, goose.UpTo(conn, "migrations", before))

	_, err = conn.ExecContext(t.Context(), `INSERT INTO permission_decisions
		(id, session_id, tool_name, decided_by, verdict, created_at) VALUES
		('a', 's', 'bash', 'assessor', 'allow', 100),
		('h', 's', 'bash', 'human', 'deny', 100),
		('r', 's', 'bash', 'rule', 'allow', 100)`)
	require.NoError(t, err)

	require.NoError(t, goose.UpTo(conn, "migrations", rename))

	sources := func() map[string]string {
		rows, err := conn.QueryContext(t.Context(), `SELECT id, decided_by FROM permission_decisions`)
		require.NoError(t, err)
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, by string
			require.NoError(t, rows.Scan(&id, &by))
			out[id] = by
		}
		require.NoError(t, rows.Err())
		return out
	}
	require.Equal(t, map[string]string{"a": "bouncer", "h": "human", "r": "rule"}, sources())

	count, err := New(conn).CountUnresolvedPermissionDecisionsSince(t.Context(), 0)
	require.NoError(t, err)
	require.Equal(t, int64(2), count, "renamed rows must still count as unresolved")

	require.NoError(t, goose.DownTo(conn, "migrations", before))
	require.Equal(t, map[string]string{"a": "assessor", "h": "human", "r": "rule"}, sources())
}

func TestMigrations_SubagentsRoundTripKeepsSessionsAndCost(t *testing.T) {
	t.Parallel()

	require.NoError(t, initGoose())

	conn, err := openDB(filepath.Join(t.TempDir(), "anvil.db"))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	conn.SetMaxOpenConns(1)

	const before, subagents = 20261010000000, 20261018000000
	require.NoError(t, goose.UpTo(conn, "migrations", before))
	_, err = conn.ExecContext(t.Context(), `INSERT INTO sessions (id, title, cost, updated_at, created_at) VALUES ('p', 'parent', 0.5, 1, 1)`)
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), `INSERT INTO sessions (id, parent_session_id, title, cost, updated_at, created_at) VALUES ('m$$c', 'p', 'child', 0.5, 1, 1)`)
	require.NoError(t, err)

	require.NoError(t, goose.UpTo(conn, "migrations", subagents))
	q := New(conn)
	// Generated queries assume the latest schema, so sessions are read with
	// plain SQL at this version.
	updatedAt := func() int64 {
		var v int64
		require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT updated_at FROM sessions WHERE id = 'm$$c'`).Scan(&v))
		return v
	}
	require.Equal(t, int64(1), updatedAt(), "marking cost rolled up isn't activity")
	_, err = conn.ExecContext(t.Context(), `UPDATE sessions SET cost_rolled_up = 0.7 WHERE id = 'm$$c'`)
	require.NoError(t, err)
	require.Equal(t, int64(1), updatedAt())
	_, err = conn.ExecContext(t.Context(), `UPDATE sessions SET cost_rolled_up = cost WHERE id = 'm$$c'`)
	require.NoError(t, err)
	require.NoError(t, q.CreateSubagent(t.Context(), CreateSubagentParams{
		SessionID: "m$$c", ParentSessionID: "p", Handle: "fixer-abcd", Origin: "task", AgentType: "fixer", Provider: "p", Model: "m",
	}))
	_, err = conn.ExecContext(t.Context(), `INSERT INTO subagent_calls (id, session_id, kind, created_at) VALUES ('m$$c', 'm$$c', 'new', 1)`)
	require.NoError(t, err)
	_, err = q.CreateMessage(t.Context(), CreateMessageParams{
		ID: "steer", SessionID: "m$$c", Role: "user", MessageType: "subagent_injection",
		Parts: `[{"type":"text","data":{"text":"<injected_message source=\"human\">use v2</injected_message>"}},` +
			`{"type":"injection","data":{"source":"human","kind":"steer","text":"use v2","call_id":"m$$c"}}]`,
	})
	require.NoError(t, err)
	var rolledUp float64
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT cost_rolled_up FROM sessions WHERE id = 'm$$c'`).Scan(&rolledUp))
	require.InDelta(t, 0.5, rolledUp, 1e-9, "existing children's cost is never rolled up again")

	// Down drops identities, links and watermarks, but keeps sessions and
	// their accumulated cost.
	require.NoError(t, goose.DownTo(conn, "migrations", before))
	var cost float64
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT cost FROM sessions WHERE id = 'p'`).Scan(&cost))
	require.InDelta(t, 0.5, cost, 1e-9)

	// Builds before this migration can't decode injection parts, so Down
	// turns injected messages into plain user messages with their text.
	var parts, msgType string
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT parts, message_type FROM messages WHERE id = 'steer'`).Scan(&parts, &msgType))
	require.Equal(t, "message", msgType)
	require.JSONEq(t, `[{"type":"text","data":{"text":"<injected_message source=\"human\">use v2</injected_message>"}},{"type":"finish","data":{"reason":"stop"}}]`, parts)

	require.NoError(t, goose.UpTo(conn, "migrations", subagents))
	_, err = q.GetSubagent(t.Context(), "m$$c")
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestMigrations_WorkflowRunMarkersBecomeReadableMetadataOnDowngrade(t *testing.T) {
	t.Parallel()

	require.NoError(t, initGoose())

	conn, err := openDB(filepath.Join(t.TempDir(), "anvil.db"))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	conn.SetMaxOpenConns(1)

	const before, links = 20261018000000, 20261019000000
	require.NoError(t, goose.UpTo(conn, "migrations", links))

	// A marker in the middle of a branch, and one that's a session's leaf.
	_, err = conn.ExecContext(t.Context(), `
		INSERT INTO sessions (id, title, updated_at, created_at, leaf_message_id) VALUES
			('s1', 't', 0, 0, 'reply'), ('s2', 't', 0, 0, 'leaf-marker');
		INSERT INTO messages (id, session_id, role, parts, created_at, updated_at, parent_message_id, message_type) VALUES
			('user', 's1', 'user', '[]', 0, 0, NULL, 'message'),
			('marker', 's1', 'system', '[{"type":"workflow_run","data":{"run_id":"r"}}]', 0, 0, 'user', 'workflow_run'),
			('reply', 's1', 'user', '[]', 0, 0, 'marker', 'message'),
			('leaf-marker', 's2', 'system', '[{"type":"workflow_run","data":{"run_id":"r2"}}]', 0, 0, NULL, 'workflow_run');`)
	require.NoError(t, err)

	require.NoError(t, goose.DownTo(conn, "migrations", before))

	rows, err := conn.QueryContext(t.Context(), `SELECT id, message_type, parts FROM messages WHERE id IN ('marker', 'leaf-marker') ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var converted []string
	for rows.Next() {
		var id, typ, parts string
		require.NoError(t, rows.Scan(&id, &typ, &parts))
		converted = append(converted, id+" "+typ+" "+parts)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{
		`leaf-marker model_change [{"type":"model_change","data":{"provider":"","model_id":""}}]`,
		`marker model_change [{"type":"model_change","data":{"provider":"","model_id":""}}]`,
	}, converted)

	marker := "marker"
	require.Equal(t, map[string]*string{"user": nil, "marker": &[]string{"user"}[0], "reply": &marker, "leaf-marker": nil},
		queryLinks(t, conn, `SELECT id, parent_message_id FROM messages`), "no message moves")
	reply, leafMarker := "reply", "leaf-marker"
	require.Equal(t, map[string]*string{"s1": &reply, "s2": &leafMarker},
		queryLinks(t, conn, `SELECT id, leaf_message_id FROM sessions`), "no leaf moves")
}

// queryLinks maps the first column of query to its second, nullable one.
func queryLinks(t *testing.T, conn *sql.DB, query string) map[string]*string {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(), query)
	require.NoError(t, err)
	defer rows.Close()
	links := map[string]*string{}
	for rows.Next() {
		var id string
		var link *string
		require.NoError(t, rows.Scan(&id, &link))
		links[id] = link
	}
	require.NoError(t, rows.Err())
	return links
}

func TestMigrations_BackgroundSubagentCallsReadExistingRowsAsForeground(t *testing.T) {
	t.Parallel()

	require.NoError(t, initGoose())

	conn, err := openDB(filepath.Join(t.TempDir(), "anvil.db"))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	conn.SetMaxOpenConns(1)

	const before = 20261019000000
	require.NoError(t, goose.UpTo(conn, "migrations", before))
	_, err = conn.ExecContext(t.Context(), `INSERT INTO sessions (id, title, updated_at, created_at) VALUES ('c', 'child', 1, 1)`)
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), `INSERT INTO subagent_calls (id, session_id, kind, created_at, finished_at) VALUES ('m$$c', 'c', 'new', 1, 2)`)
	require.NoError(t, err)

	require.NoError(t, goose.Up(conn, "migrations"))
	call, err := New(conn).GetSubagentCall(t.Context(), "m$$c")
	require.NoError(t, err)
	require.Zero(t, call.Background)
	require.Empty(t, call.State)
	require.False(t, call.NotifiedAt.Valid)
	undelivered, err := New(conn).ListPendingBackgroundCalls(t.Context())
	require.NoError(t, err)
	require.Empty(t, undelivered, "foreground rows are never notices")

	require.NoError(t, goose.DownTo(conn, "migrations", before))
}

func TestMigrations_QuestionUpdatedAtStartsAtItsLatestTime(t *testing.T) {
	t.Parallel()

	require.NoError(t, initGoose())

	conn, err := openDB(filepath.Join(t.TempDir(), "anvil.db"))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	conn.SetMaxOpenConns(1)

	const before, stamped = 20261217000000, 20261217000001
	require.NoError(t, goose.UpTo(conn, "migrations", before))
	_, err = conn.ExecContext(t.Context(), `PRAGMA foreign_keys = OFF`)
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), `INSERT INTO lead_questions
		(id, lead_session_id, chief_session_id, body, created_at, answer_sent_at, resolved_at) VALUES
		(1, 'l', 'c', 'open', 100, NULL, NULL),
		(2, 'l', 'c', 'in flight', 100, 200, NULL),
		(3, 'l', 'c', 'read', 100, 200, 300)`)
	require.NoError(t, err)

	require.NoError(t, goose.UpTo(conn, "migrations", stamped))

	rows, err := conn.QueryContext(t.Context(), `SELECT id, updated_at FROM lead_questions ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	got := map[int64]int64{}
	for rows.Next() {
		var id, at int64
		require.NoError(t, rows.Scan(&id, &at))
		got[id] = at
	}
	require.NoError(t, rows.Err())
	require.Equal(t, map[int64]int64{1: 100, 2: 200, 3: 300}, got)
}
