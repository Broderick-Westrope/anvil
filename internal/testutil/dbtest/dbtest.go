// Package dbtest gives tests a data directory holding an already migrated
// database, so each [db.Connect] in a test skips running every migration.
package dbtest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/db"
)

var (
	templateOnce  sync.Once
	templateBytes []byte
	templateErr   error
)

// DataDir returns a new temporary data directory whose anvil.db is a copy
// of a database migrated to the current schema. [db.Connect] on it still
// runs goose, which finds every migration applied.
func DataDir(t testing.TB) string {
	t.Helper()
	templateOnce.Do(func() {
		templateBytes, templateErr = migratedTemplate()
	})
	if templateErr != nil {
		t.Fatalf("build migrated database template: %v", templateErr)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "anvil.db"), templateBytes, 0o644); err != nil {
		t.Fatalf("write migrated database: %v", err)
	}
	return dir
}

func migratedTemplate() ([]byte, error) {
	dir, err := os.MkdirTemp("", "anvil-dbtest-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	ctx := context.Background()
	conn, err := db.Connect(ctx, dir)
	if err != nil {
		return nil, err
	}
	snapshot := filepath.Join(dir, "template.db")
	_, err = conn.ExecContext(ctx, "VACUUM INTO ?", snapshot)
	if releaseErr := db.Release(dir); err == nil {
		err = releaseErr
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot migrated database: %w", err)
	}
	return os.ReadFile(snapshot)
}
