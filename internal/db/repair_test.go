package db

import (
	"context"
	"database/sql"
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

func TestConnect_RestoresTablesAndIndexesAnEditedMigrationNeverApplied(t *testing.T) {
	t.Cleanup(ResetPool)
	dataDir := staleDataDir(t,
		"DROP TABLE session_runners",
		"DROP INDEX idx_resume_markers_call",
	)

	conn, err := Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = Release(dataDir) })

	var n int
	require.NoError(t, conn.QueryRowContext(t.Context(),
		"SELECT count(*) FROM sqlite_master WHERE name IN ('session_runners', 'idx_resume_markers_call')").Scan(&n))
	require.Equal(t, 2, n)
}

func TestConnect_RefusesASchemaItCannotRepair(t *testing.T) {
	t.Cleanup(ResetPool)
	// A NOT NULL column without a default can't be added to a table that
	// has rows.
	dataDir := staleDataDir(t,
		"INSERT INTO resume_markers (instance_id, pid, session_id, created_at) VALUES ('i', 1, 's', 1)",
		"ALTER TABLE resume_markers DROP COLUMN created_at",
	)

	_, err := Connect(t.Context(), dataDir)

	require.ErrorContains(t, err, "resume_markers")
	require.ErrorContains(t, err, "created_at")
}

func TestConnect_LeavesAMatchingSchemaAlone(t *testing.T) {
	t.Cleanup(ResetPool)
	dataDir := staleDataDir(t)
	conn, err := openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	before, err := readSchema(context.Background(), conn)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	_, err = Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = Release(dataDir) })

	conn, err = openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	defer conn.Close()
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
