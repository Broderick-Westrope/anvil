package db

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// staleResumeMarkers is resume_markers as a hosts-branch build created it
// on 18 Dec, before the branch folded close_lead and last_question into
// the migration goose had already recorded.
const staleResumeMarkers = `CREATE TABLE resume_markers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    instance_id TEXT NOT NULL,
    pid INTEGER NOT NULL,
    start_token INTEGER NOT NULL DEFAULT 0,
    session_id TEXT NOT NULL,
    turn_id TEXT NOT NULL DEFAULT '',
    assistant_message_id TEXT NOT NULL DEFAULT '',
    leaf_message_id TEXT NOT NULL DEFAULT '',
    call_id TEXT NOT NULL DEFAULT '',
    last_step_finished INTEGER NOT NULL DEFAULT 1,
    due_to_compact INTEGER NOT NULL DEFAULT 0,
    deferred_calls TEXT NOT NULL DEFAULT '[]',
    agent_type TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    wake INTEGER NOT NULL DEFAULT 0,
    harness_prompt INTEGER NOT NULL DEFAULT 0,
    user_turn INTEGER NOT NULL DEFAULT 0,
    unwatched INTEGER NOT NULL DEFAULT 0,
    continues_user_turn INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
)`

// staleDataDir returns a data directory whose database goose finds fully
// migrated but whose schema has drifted by stmts.
func staleDataDir(t *testing.T, stmts ...string) string {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := Connect(t.Context(), dataDir)
	require.NoError(t, err)
	for _, stmt := range stmts {
		_, err := conn.ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}
	require.NoError(t, Release(dataDir))
	return dataDir
}

func columnNames(t *testing.T, dataDir, tableName string) []string {
	t.Helper()
	conn, err := openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	defer conn.Close()
	columns, err := readColumns(t.Context(), conn, tableName)
	require.NoError(t, err)
	return sortedKeys(columns)
}

func TestConnect_AddsColumnsAnEditedMigrationNeverApplied(t *testing.T) {
	t.Cleanup(ResetPool)
	dataDir := staleDataDir(t,
		"DROP TABLE resume_markers",
		staleResumeMarkers,
		"ALTER TABLE restart_carry DROP COLUMN attempts",
	)
	require.NotContains(t, columnNames(t, dataDir, "resume_markers"), "close_lead")

	conn, err := Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = Release(dataDir) })

	err = New(conn).InsertResumeMarker(t.Context(), InsertResumeMarkerParams{
		InstanceID: "i", Pid: 1, SessionID: "s", DeferredCalls: "[]", CloseLead: 1, LastQuestion: 7, CreatedAt: 1,
	})
	require.NoError(t, err)
	markers, err := New(conn).ListResumeMarkers(t.Context(), "i")
	require.NoError(t, err)
	require.Len(t, markers, 1)
	require.Equal(t, int64(1), markers[0].CloseLead)
	require.Equal(t, int64(7), markers[0].LastQuestion)
	require.Contains(t, columnNames(t, dataDir, "restart_carry"), "attempts")
}

func TestConnect_RestoresATableAnEditedMigrationNeverApplied(t *testing.T) {
	t.Cleanup(ResetPool)
	dataDir := staleDataDir(t, "DROP TABLE session_runners")

	conn, err := Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = Release(dataDir) })

	_, err = conn.ExecContext(t.Context(), "INSERT INTO session_runners (session_id, instance_id, pid, claimed_at) VALUES ('s', 'i', 1, 1)")
	require.NoError(t, err)
}

func TestRepairSchema_AddsWhatItCanAndNamesWhatItCant(t *testing.T) {
	t.Cleanup(ResetPool)
	dataDir := staleDataDir(t,
		"INSERT INTO resume_markers (instance_id, pid, session_id, created_at) VALUES ('i', 1, 's', 1)",
		// NOT NULL without a default can't be added to a table with rows.
		"ALTER TABLE resume_markers DROP COLUMN created_at",
		"ALTER TABLE resume_markers DROP COLUMN close_lead",
	)
	conn, err := openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	defer conn.Close()

	err = RepairSchema(t.Context(), conn)

	require.ErrorContains(t, err, "resume_markers.created_at")
	require.NotContains(t, err.Error(), "close_lead")
	columns, err := readColumns(t.Context(), conn, "resume_markers")
	require.NoError(t, err)
	require.Contains(t, columns, "close_lead", "the column it could add is added")
	require.NotContains(t, columns, "created_at")
}

func TestConnect_OpensADatabaseItCantFullyRepair(t *testing.T) {
	t.Cleanup(ResetPool)
	dataDir := staleDataDir(t,
		"INSERT INTO resume_markers (instance_id, pid, session_id, created_at) VALUES ('i', 1, 's', 1)",
		"ALTER TABLE resume_markers DROP COLUMN created_at",
	)

	logs := captureLogs(t)

	conn, err := Connect(t.Context(), dataDir)

	require.NoError(t, err, "only the queries naming the column fail")
	require.Contains(t, logs.String(), "Failed to repair the database schema")
	require.Contains(t, logs.String(), "resume_markers.created_at")
	t.Cleanup(func() { _ = Release(dataDir) })
	require.NoError(t, conn.PingContext(t.Context()))
}

func TestPlan_SkipsColumnsAddColumnRefuses(t *testing.T) {
	t.Parallel()
	want := schema{"t": {columns: map[string]column{
		"ok":      {name: "ok", typ: "INTEGER", notNull: true, dflt: nullString("0")},
		"expr":    {name: "expr", typ: "INTEGER", notNull: true, dflt: nullString("strftime('%s','now')")},
		"nodflt":  {name: "nodflt", typ: "TEXT", notNull: true},
		"null":    {name: "null", typ: "TEXT"},
		"present": {name: "present", typ: "TEXT"},
	}}, "new": {create: "CREATE TABLE new (id INTEGER)"}}
	have := schema{"t": {columns: map[string]column{"present": {name: "present", typ: "TEXT"}}}}

	repairs, unrepairable := plan(want, have)

	require.Equal(t, []string{
		"CREATE TABLE new (id INTEGER)",
		`ALTER TABLE "t" ADD COLUMN "null" TEXT`,
		`ALTER TABLE "t" ADD COLUMN "ok" INTEGER NOT NULL DEFAULT 0`,
	}, repairs)
	require.Equal(t, []string{"t.expr", "t.nodflt"}, unrepairable)
}

func TestLiteralDefaults(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{
		"0": true, "-1": true, "+2.5": true, "'[]'": true, "'it''s'": true, "''": true, "NULL": true, "true": true, "FALSE": true,
		"strftime('%s','now')": false, "CURRENT_TIMESTAMP": false, "'a' || 'b'": false, "1 + 1": false, "'a'b'": false, "": false,
	} {
		require.Equal(t, want, literal.MatchString(value), value)
	}
}

func TestConnect_LeavesAMatchingSchemaAlone(t *testing.T) {
	t.Cleanup(ResetPool)
	dataDir := staleDataDir(t)
	conn, err := openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	before, err := readSchema(context.Background(), conn)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	logs := captureLogs(t)
	_, err = Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = Release(dataDir) })
	require.NotContains(t, logs.String(), "repair")

	conn, err = openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, RepairSchema(t.Context(), conn))
	after, err := readSchema(context.Background(), conn)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestAddColumn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		col  column
		want string
	}{
		{"nullable", column{name: "note", typ: "TEXT"}, `ALTER TABLE "t" ADD COLUMN "note" TEXT`},
		{"not null with default", column{name: "n", typ: "INTEGER", notNull: true, dflt: nullString("0")}, `ALTER TABLE "t" ADD COLUMN "n" INTEGER NOT NULL DEFAULT 0`},
		{"default only", column{name: "s", typ: "TEXT", dflt: nullString("'[]'")}, `ALTER TABLE "t" ADD COLUMN "s" TEXT DEFAULT '[]'`},
		{"quoted name", column{name: `a"b`, typ: "TEXT"}, `ALTER TABLE "t" ADD COLUMN "a""b" TEXT`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, addColumn("t", tc.col))
		})
	}
}

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

// captureLogs sends the default logger to a buffer for the test, so the
// test can't run in parallel.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}
