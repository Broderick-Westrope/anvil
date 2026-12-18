package cmd

import (
	"fmt"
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
