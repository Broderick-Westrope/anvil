package cmd

import (
	"fmt"
	"os"
	"slices"
	"testing"
)

// TestMain refuses to run this test binary as `anvil serve`: a test that
// lets ensureHost start a host would otherwise spawn the test binary with
// serve arguments and leave it running.
func TestMain(m *testing.M) {
	if slices.Contains(os.Args[1:], "serve") {
		_, _ = fmt.Fprintln(os.Stderr, "the cmd test binary can't run as anvil serve")
		os.Exit(3)
	}
	os.Exit(m.Run())
}
