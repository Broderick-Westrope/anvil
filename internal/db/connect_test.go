package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestConnect_SharesConnectionForSameDataDir(t *testing.T) {
	t.Cleanup(ResetPool)

	dataDir := t.TempDir()

	conn1, err := Connect(context.Background(), dataDir)
	require.NoError(t, err)

	conn2, err := Connect(context.Background(), dataDir)
	require.NoError(t, err)

	require.Same(t, conn1, conn2, "should return the same *sql.DB for the same data dir")

	// Releasing once should not close the connection.
	require.NoError(t, Release(dataDir))
	require.NoError(t, conn1.PingContext(context.Background()), "connection should still be usable after partial release")

	// Releasing again should close it.
	require.NoError(t, Release(dataDir))
	require.Error(t, conn1.PingContext(context.Background()), "connection should be closed after final release")
}

func TestConnect_SeparateConnectionsForDifferentDataDirs(t *testing.T) {
	t.Cleanup(ResetPool)

	dir1 := t.TempDir()
	dir2 := t.TempDir()

	conn1, err := Connect(context.Background(), dir1)
	require.NoError(t, err)

	conn2, err := Connect(context.Background(), dir2)
	require.NoError(t, err)

	require.NotSame(t, conn1, conn2, "different data dirs should get different connections")

	require.NoError(t, Release(dir1))
	require.NoError(t, Release(dir2))
}

func TestConnect_ConcurrentCallersShareOneConnection(t *testing.T) {
	t.Cleanup(ResetPool)

	dataDir := t.TempDir()
	const callers = 8
	conns := make([]*sql.DB, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			conns[i], errs[i] = Connect(t.Context(), dataDir)
		})
	}
	wg.Wait()

	for i := range callers {
		require.NoError(t, errs[i])
		require.Same(t, conns[0], conns[i])
	}
	for range callers - 1 {
		require.NoError(t, Release(dataDir))
	}
	require.NoError(t, conns[0].PingContext(t.Context()), "one reference is still held")
	require.NoError(t, Release(dataDir))
	require.Error(t, conns[0].PingContext(t.Context()), "the last release closes it")
}

func TestConnect_RetriesAFailedOpen(t *testing.T) {
	t.Cleanup(ResetPool)

	dataDir := filepath.Join(t.TempDir(), "missing")
	_, err := Connect(t.Context(), dataDir)
	require.Error(t, err)

	require.NoError(t, os.Mkdir(dataDir, 0o755))
	conn, err := Connect(t.Context(), dataDir)
	require.NoError(t, err)
	require.NoError(t, conn.PingContext(t.Context()))
	require.NoError(t, Release(dataDir))
}

func TestResetPool_ClosesPooledConnections(t *testing.T) {
	t.Cleanup(ResetPool)

	conn, err := Connect(t.Context(), t.TempDir())
	require.NoError(t, err)

	ResetPool()
	require.Error(t, conn.PingContext(t.Context()))
}

func TestRelease_NoopForUnknownDataDir(t *testing.T) {
	t.Cleanup(ResetPool)

	require.NoError(t, Release("/nonexistent/path"), "releasing unknown data dir should not error")
}

func TestConnectGlobal_OpensAndReleasesConnection(t *testing.T) {
	t.Cleanup(ResetPool)

	globalDir := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", globalDir)

	conn, err := ConnectGlobal(context.Background())
	require.NoError(t, err)
	require.NotNil(t, conn)

	// Connection should be usable.
	require.NoError(t, conn.PingContext(context.Background()))

	// Releasing should close it.
	require.NoError(t, ReleaseGlobal())
	require.Error(t, conn.PingContext(context.Background()), "connection should be closed after release")
}

func TestConnectGlobal_SharesPoolWithConnect(t *testing.T) {
	t.Cleanup(ResetPool)

	globalDir := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", globalDir)

	// Open via ConnectGlobal.
	conn1, err := ConnectGlobal(context.Background())
	require.NoError(t, err)

	// Open the same path via Connect.
	conn2, err := Connect(context.Background(), globalDir)
	require.NoError(t, err)

	require.Same(t, conn1, conn2, "ConnectGlobal and Connect should share the same pooled connection")

	require.NoError(t, Release(globalDir))
	require.NoError(t, ReleaseGlobal())
}

func TestConnectGlobal_CreatesDirectoryIfMissing(t *testing.T) {
	t.Cleanup(ResetPool)

	// Point ANVIL_GLOBAL_DATA at a subdirectory that does not exist.
	base := t.TempDir()
	nested := base + "/deep/nested/dir"
	t.Setenv("ANVIL_GLOBAL_DATA", nested)

	conn, err := ConnectGlobal(context.Background())
	require.NoError(t, err)
	require.NotNil(t, conn)

	require.NoError(t, ReleaseGlobal())
}

func TestReleaseGlobal_NoopWhenNotConnected(t *testing.T) {
	t.Cleanup(ResetPool)

	globalDir := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", globalDir)

	require.NoError(t, ReleaseGlobal(), "releasing without prior connect should not error")
}

func TestConnect_AppliesMissingOlderMigration(t *testing.T) {
	t.Cleanup(ResetPool)
	require.NoError(t, initGoose())

	// A branch build left a migration newer than the one main is adding,
	// so main's migration is older than the newest applied version.
	dataDir := t.TempDir()
	conn, err := openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	const chiefAndLeads = 20261207120000
	require.NoError(t, goose.UpTo(conn, "migrations", chiefAndLeads-1))
	_, err = conn.ExecContext(t.Context(),
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, chiefAndLeads+1)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	conn, err = Connect(t.Context(), dataDir)
	require.NoError(t, err)
	var count int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM leads`).Scan(&count))
	require.NoError(t, Release(dataDir))
}

func TestOpenAndMigrateSource_AppliesMissingOlderMigration(t *testing.T) {
	require.NoError(t, initGoose())

	path := filepath.Join(t.TempDir(), "anvil.db")
	conn, err := openDB(path)
	require.NoError(t, err)
	const chiefAndLeads = 20261207120000
	require.NoError(t, goose.UpTo(conn, "migrations", chiefAndLeads-1))
	_, err = conn.ExecContext(t.Context(),
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, chiefAndLeads+1)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	source, err := OpenAndMigrateSource(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, source.Close()) })
	var count int
	require.NoError(t, source.QueryRowContext(t.Context(), `SELECT count(*) FROM leads`).Scan(&count))
}

func TestConnect_AppliesTheLeadLabelMigrationOutOfOrder(t *testing.T) {
	t.Cleanup(ResetPool)
	require.NoError(t, initGoose())

	dataDir := t.TempDir()
	conn, err := openDB(filepath.Join(dataDir, "anvil.db"))
	require.NoError(t, err)
	const leadLabel = 20261217000000
	require.NoError(t, goose.UpTo(conn, "migrations", leadLabel-1))
	_, err = conn.ExecContext(t.Context(),
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, leadLabel+1)
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	conn, err = Connect(t.Context(), dataDir)
	require.NoError(t, err)
	var count int
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM leads WHERE label = ''`).Scan(&count))
	require.NoError(t, conn.QueryRowContext(t.Context(), `SELECT count(*) FROM lead_questions WHERE chief_verdict = '' AND chief_reason = ''`).Scan(&count))
	require.NoError(t, Release(dataDir))
}

// Not parallel: openPooled adds each database to the package's pool, which
// other tests reset.
func TestConcurrentOpensMigrateOnce(t *testing.T) {
	for range 5 {
		dbPath := filepath.Join(t.TempDir(), "anvil.db")
		errs := make(chan error, 4)
		for range 4 {
			go func() {
				conn, err := openPooled(t.Context(), dbPath)
				if err == nil {
					err = conn.Close()
				}
				errs <- err
			}()
		}
		for range 4 {
			require.NoError(t, <-errs, "a process opening the database while another migrates it must not fail")
		}
	}
}
