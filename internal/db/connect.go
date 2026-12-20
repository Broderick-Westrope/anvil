package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/pressly/goose/v3"
)

var (
	pragmas = map[string]string{
		"foreign_keys":  "ON",
		"journal_mode":  "WAL",
		"page_size":     "4096",
		"temp_store":    "MEMORY",
		"cache_size":    "-8000",
		"synchronous":   "NORMAL",
		"secure_delete": "ON",
		"busy_timeout":  "30000",
	}
	gooseInitOnce sync.Once
	gooseInitErr  error
)

//go:embed migrations/*.sql
var FS embed.FS

func init() {
	goose.SetBaseFS(FS)

	if testing.Testing() {
		goose.SetLogger(goose.NopLogger())
	}
}

// connEntry holds a shared database connection and its reference count.
// Its db and err are set, under poolMu, before ready closes.
type connEntry struct {
	ready    chan struct{}
	db       *sql.DB
	err      error
	refCount int
}

var (
	pool   = make(map[string]*connEntry)
	poolMu sync.Mutex
)

// Connect opens a SQLite database connection for the given data
// directory and runs migrations. If a connection to the same database
// file already exists, the existing connection is returned with its
// reference count incremented. Callers must pair each Connect with a
// [Release] when they no longer need the connection.
func Connect(ctx context.Context, dataDir string) (*sql.DB, error) {
	if dataDir == "" {
		return nil, fmt.Errorf("data.dir is not set")
	}

	dbPath := filepath.Join(dataDir, "anvil.db")
	return connectToPath(ctx, dbPath)
}

// Release decrements the reference count for the database at the given
// data directory. When the count reaches zero the underlying connection
// is closed and removed from the pool.
func Release(dataDir string) error {
	dbPath := filepath.Join(dataDir, "anvil.db")
	return releaseByPath(dbPath)
}

// ConnectGlobal opens a SQLite database connection for the global data
// directory and runs migrations. It behaves like [Connect] but derives
// the database path from [config.GlobalDataDir]. The parent directory
// is created if it does not exist. Callers must pair each ConnectGlobal
// with a [ReleaseGlobal] when they no longer need the connection.
func ConnectGlobal(ctx context.Context) (*sql.DB, error) {
	dir := config.GlobalDataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create global data directory: %w", err)
	}

	dbPath := filepath.Join(dir, "anvil.db")
	return connectToPath(ctx, dbPath)
}

// ReleaseGlobal decrements the reference count for the global database.
// When the count reaches zero the underlying connection is closed and
// removed from the pool.
func ReleaseGlobal() error {
	dbPath := filepath.Join(config.GlobalDataDir(), "anvil.db")
	return releaseByPath(dbPath)
}

// connectToPath is the shared implementation for opening a pooled
// SQLite connection at the given database file path.
func connectToPath(ctx context.Context, dbPath string) (*sql.DB, error) {
	// Resolve to an absolute path so that different relative paths to
	// the same file share a single connection.
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		absPath = dbPath
	}

	// Opening and migrating happen outside poolMu, so connections to
	// different files don't wait on each other; callers asking for a file
	// that is still opening wait on its entry instead.
	poolMu.Lock()
	entry, opening := pool[absPath]
	if !opening {
		entry = &connEntry{ready: make(chan struct{})}
		pool[absPath] = entry
	}
	entry.refCount++
	poolMu.Unlock()

	if opening {
		<-entry.ready
		return entry.db, entry.err
	}

	conn, err := openPooled(ctx, dbPath)
	poolMu.Lock()
	if err != nil {
		delete(pool, absPath)
	}
	entry.db = conn
	entry.err = err
	poolMu.Unlock()
	close(entry.ready)
	return conn, err
}

// openPooled opens the database file at dbPath and migrates it to the
// current schema.
func openPooled(ctx context.Context, dbPath string) (*sql.DB, error) {
	conn, err := openDB(dbPath)
	if err != nil {
		return nil, err
	}

	// Serialize all access through a single connection. SQLite
	// serializes writes at the file level anyway, and allowing multiple
	// pool connections to interleave writes/checkpoints (especially
	// under concurrent sub-agents) has caused WAL/header desync
	// resulting in SQLITE_NOTADB (26) on the next open.
	conn.SetMaxOpenConns(1)

	release, err := migrationLock(ctx, dbPath)
	if err != nil {
		conn.Close()
		return nil, err
	}
	defer release()

	if err = conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}

	if err := initGoose(); err != nil {
		conn.Close()
		slog.Error("Failed to initialize goose", "error", err)
		return nil, fmt.Errorf("failed to initialize goose: %w", err)
	}

	if err := goose.Up(conn, "migrations", goose.WithAllowMissing()); err != nil {
		conn.Close()
		slog.Error("Failed to apply migrations", "error", err)
		return nil, fmt.Errorf("failed to apply migrations: %w", err)
	}
	// Only the queries naming what's missing fail, so the open goes on; a
	// host's restart checks again and refuses.
	if err := RepairSchema(ctx, conn); err != nil {
		slog.Error("Failed to repair the database schema", "error", err)
	}
	return conn, nil
}

// migrateLockTimeout bounds how long opening waits for another process to
// finish setting up or migrating the same database.
const migrateLockTimeout = 2 * time.Minute

// migrationLock takes the lock beside the database file that opening
// holds while it first touches the file and migrates it. goose takes no
// lock of its own, so two processes opening a database at once (windows
// re-execing onto a new build) would both apply the same migration, and a
// plain ADD COLUMN fails the second time; a new file's journal mode
// switch collides the same way.
func migrationLock(ctx context.Context, dbPath string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, migrateLockTimeout)
	defer cancel()
	release, err := lock.File(ctx, dbPath+".migrate.lock")
	if err != nil {
		return nil, fmt.Errorf("wait for another process opening %s: %w", dbPath, err)
	}
	return release, nil
}

// releaseByPath is the shared implementation for releasing a pooled
// connection identified by its database file path.
func releaseByPath(dbPath string) error {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		absPath = dbPath
	}

	poolMu.Lock()
	defer poolMu.Unlock()

	entry, ok := pool[absPath]
	if !ok {
		return nil
	}

	entry.refCount--
	if entry.refCount > 0 {
		return nil
	}

	delete(pool, absPath)
	return entry.db.Close()
}

// ResetPool closes all pooled connections and clears the pool. This is
// intended for use in tests to ensure a clean state between test cases.
func ResetPool() {
	poolMu.Lock()
	defer poolMu.Unlock()
	for path, entry := range pool {
		if entry.db != nil {
			entry.db.Close()
		}
		delete(pool, path)
	}
}

// OpenAndMigrateSource opens a SQLite database at the given path, runs
// goose migrations to bring it to the current schema, and returns it.
// The caller is responsible for closing the returned DB. This is
// intended for opening per-project databases during data migration into
// the global database.
func OpenAndMigrateSource(ctx context.Context, sourcePath string) (*sql.DB, error) {
	sourceDB, err := openDB(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open source database: %w", err)
	}

	sourceDB.SetMaxOpenConns(1)

	if err := sourceDB.PingContext(ctx); err != nil {
		sourceDB.Close()
		return nil, fmt.Errorf("failed to ping source database: %w", err)
	}

	if err := initGoose(); err != nil {
		sourceDB.Close()
		return nil, fmt.Errorf("failed to initialize goose: %w", err)
	}

	if err := goose.Up(sourceDB, "migrations", goose.WithAllowMissing()); err != nil {
		sourceDB.Close()
		return nil, fmt.Errorf("failed to apply migrations to source: %w", err)
	}

	return sourceDB, nil
}

func initGoose() error {
	gooseInitOnce.Do(func() {
		goose.SetBaseFS(FS)
		gooseInitErr = goose.SetDialect("sqlite3")
	})

	return gooseInitErr
}
