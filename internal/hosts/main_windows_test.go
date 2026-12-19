package hosts_test

import (
	"fmt"
	"os"
	"testing"
)

// TestMain skips the package on Windows, where hosts don't run: there is
// no socket endpoint and no flock, so the package builds only for the
// standalone fallback, and its tests wait on locks and processes that
// never come.
func TestMain(m *testing.M) {
	fmt.Println("skipping: hosts don't run on Windows")
	os.Exit(0)
}
