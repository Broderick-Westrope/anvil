// Package reload supports replacing a running Anvil process with the binary
// currently on disk while resuming the same session.
package reload

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// EnvHandoff names the variable through which a reloading process passes
// the handoff file path to its replacement.
const EnvHandoff = "ANVIL_RELOAD_HANDOFF"

// The variables through which a restarting host passes its instance ID
// and host lock to the process its exec starts.
const (
	EnvInstanceID = "ANVIL_RELOAD_INSTANCE_ID"
	EnvLockFD     = "ANVIL_RELOAD_LOCK_FD"
)

// Passed is what a restart passes across its exec: the instance ID the
// new process carries on as, and the descriptor of the host lock it
// keeps holding. LockFD is 0 when no lock was passed.
type Passed struct {
	InstanceID string
	LockFD     int
}

// PassEnv returns the environment entries that pass p.
func PassEnv(p Passed) []string {
	return []string{EnvInstanceID + "=" + p.InstanceID, EnvLockFD + "=" + strconv.Itoa(p.LockFD)}
}

// StartupPassed returns what a restart passed to this process, captured
// by CaptureStartup; the zero Passed when it wasn't started by one.
func StartupPassed() Passed {
	startupMu.RLock()
	defer startupMu.RUnlock()
	return startupPassed
}

// Package init order note. CaptureStartup runs first thing in main, but
// every package init (and package-level var initialiser) still runs before
// it. A survey of `go list -deps .` found none that mutate the process
// environment (no Setenv/Unsetenv/Clearenv), so the captured environment is
// exactly what Anvil inherited. Several inits do read env; with
// GODEBUG=inittrace=1 the old godotenv/autoload init ran partway through
// initialisation, so a project .env used to reach these readers and now
// does not; they see only the inherited environment:
//
//   - internal/shell: ANVIL_CORE_UTILS.
//   - internal/dns: TERMUX_VERSION.
//   - mattn/go-runewidth and charmbracelet/x/ansi: RUNEWIDTH_EASTASIAN,
//     LC_ALL, LC_CTYPE, LANG.
//   - grpc internal/binarylog: GRPC_BINARY_LOG_FILTER.
//   - itchyny/gojq: GOJQ_DEBUG.
//   - golang.org/x/net/http2: GODEBUG, DEBUG_HTTP2_GOROUTINES.
//
// Readers that ran before autoload (grpc envconfig, the MCP SDK's
// mcpgodebug, u-root upath) never saw .env and are unchanged.

var (
	startupMu      sync.RWMutex
	startupEnv     []string
	startupHandoff string
	startupPassed  Passed
	startupDone    bool
)

// CaptureStartup records the inherited environment and removes the
// variables a reload passes from the process, keeping their values for
// StartupHandoffPath and StartupPassed.
func CaptureStartup() {
	env := os.Environ()
	handoff := os.Getenv(EnvHandoff)
	passed := Passed{InstanceID: os.Getenv(EnvInstanceID)}
	passed.LockFD, _ = strconv.Atoi(os.Getenv(EnvLockFD))
	if passed.InstanceID == "" {
		passed = Passed{}
	}

	startupMu.Lock()
	startupEnv = withoutPassed(env)
	startupHandoff = handoff
	startupPassed = passed
	startupDone = true
	startupMu.Unlock()

	// Children (MCP servers, jobs) inherit from StartupEnv or the live
	// environment; neither should carry what a reload passed.
	for _, name := range passedVars {
		_ = os.Unsetenv(name)
	}
}

// passedVars are the variables a reload passes to its replacement.
var passedVars = []string{EnvHandoff, EnvInstanceID, EnvLockFD}

// StartupEnv returns the environment captured by CaptureStartup, without
// the variables a reload passes. Before CaptureStartup runs it falls back
// to the current environment, still without them.
func StartupEnv() []string {
	startupMu.RLock()
	defer startupMu.RUnlock()
	if !startupDone {
		return withoutPassed(os.Environ())
	}
	return slices.Clone(startupEnv)
}

// StartupHandoffPath returns the handoff path inherited at startup, or ""
// if none was inherited.
func StartupHandoffPath() string {
	startupMu.RLock()
	defer startupMu.RUnlock()
	return startupHandoff
}

func withoutPassed(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if slices.Contains(passedVars, name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
