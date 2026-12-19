package cmd

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
	"testing"
)

func TestMain(m *testing.M) {
	if slices.Contains(os.Args[1:], "serve") {
		_, _ = fmt.Fprintln(os.Stderr, "the cmd test binary can't run as anvil serve")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

// captureLogs sends the default logger to a buffer until the test ends. A
// test that calls it can't run in parallel.
func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	logs := &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return logs
}
