package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/testutil/dbtest"
)

func TestRepairSchemaChecksTheAppsDatabase(t *testing.T) {
	t.Parallel()
	require.NoError(t, (&App{}).RepairSchema(t.Context()), "an app without a database has nothing to check")
	dataDir := dbtest.DataDir(t)
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	_, err = conn.ExecContext(t.Context(), "INSERT INTO resume_markers (instance_id, pid, session_id, created_at) VALUES ('i', 1, 's', 1)")
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), "ALTER TABLE resume_markers DROP COLUMN created_at")
	require.NoError(t, err)

	err = (&App{conn: conn}).RepairSchema(t.Context())

	require.ErrorContains(t, err, "resume_markers.created_at")
}
