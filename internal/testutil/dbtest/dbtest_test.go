package dbtest_test

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/testutil/dbtest"
	"github.com/stretchr/testify/require"
)

func TestADataDirHoldsTheCurrentSchema(t *testing.T) {
	t.Parallel()
	fresh, err := db.Connect(t.Context(), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { fresh.Close() })
	seeded, err := db.Connect(t.Context(), dbtest.DataDir(t))
	require.NoError(t, err)
	t.Cleanup(func() { seeded.Close() })

	require.Equal(t, schema(t, fresh), schema(t, seeded))
	require.Equal(t, version(t, fresh), version(t, seeded))
}

func TestEachDataDirIsItsOwnDatabase(t *testing.T) {
	t.Parallel()
	first, err := db.Connect(t.Context(), dbtest.DataDir(t))
	require.NoError(t, err)
	t.Cleanup(func() { first.Close() })
	second, err := db.Connect(t.Context(), dbtest.DataDir(t))
	require.NoError(t, err)
	t.Cleanup(func() { second.Close() })

	_, err = db.New(first).CreateSession(t.Context(), db.CreateSessionParams{ID: "only-in-first", Title: "first"})
	require.NoError(t, err)

	var n int
	require.NoError(t, second.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM sessions").Scan(&n))
	require.Zero(t, n)
}

func schema(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(), "SELECT type || ' ' || name || ' ' || COALESCE(sql, '') FROM sqlite_schema ORDER BY type, name")
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, out)
	return out
}

func version(t *testing.T, conn *sql.DB) int64 {
	t.Helper()
	var v int64
	require.NoError(t, conn.QueryRowContext(t.Context(), "SELECT MAX(version_id) FROM goose_db_version WHERE is_applied").Scan(&v))
	return v
}

// A template that silently came out empty would still pass the schema test,
// since db.Connect migrates an empty file, but every test would pay for the
// migrations again.
func TestADataDirHoldsADatabaseBeforeItsFirstConnect(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(dbtest.DataDir(t), "anvil.db"))
	require.NoError(t, err)
	require.True(t, bytes.HasPrefix(data, []byte("SQLite format 3\x00")), "the copied file is a SQLite database")
}
