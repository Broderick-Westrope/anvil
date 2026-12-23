// Package reload supports replacing a running Anvil process with the binary
// currently on disk while resuming the same session.
package reload

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/config"
)

// EnvHandoff names the variable through which a reloading process passes
// the handoff file path to its replacement.
const EnvHandoff = "ANVIL_RELOAD_HANDOFF"

const (
	EnvInstanceID = "ANVIL_RELOAD_INSTANCE_ID"
	EnvLockFD     = "ANVIL_RELOAD_LOCK_FD"
	EnvModels     = "ANVIL_RELOAD_MODELS"
)

// EnvResumeToken holds the token a terminal gives the first process on a
// pty for Program Resume reports (OSC 7577). Only the window that got it
// may report: a tool shell, MCP server or host that kept it could register
// its own command to run as the user after a restart. So it is removed from
// the environment like what a reload passes, and handed only to an Anvil
// window that replaces this one (ResumeTokenEnv).
const EnvResumeToken = "OSC7577_TOKEN"

// Passed is what a restart passes across its exec: the instance ID the
// new process carries on as, the descriptor of the host lock it keeps
// holding, and the models chosen in the instance. LockFD is 0 when no lock
// was passed. Models are the instance's pinned choices
// (config.RuntimeOverrides.Models): they live only in memory and outrank
// the config files, so without passing them a restart would bring back
// whatever model the files name.
type Passed struct {
	InstanceID string
	LockFD     int
	Models     map[config.SelectedModelType]config.SelectedModel
}

func PassEnv(p Passed) []string {
	var env []string
	if p.InstanceID != "" {
		env = append(env, EnvInstanceID+"="+p.InstanceID)
	}
	if p.LockFD != 0 {
		env = append(env, EnvLockFD+"="+strconv.Itoa(p.LockFD))
	}
	if len(p.Models) > 0 {
		// Map keys marshal sorted, so the value is stable.
		if models, err := json.Marshal(p.Models); err == nil {
			env = append(env, EnvModels+"="+string(models))
		}
	}
	return env
}

// passedModels decodes the models a restart passed, or nil when it passed
// none or they don't decode.
func passedModels(value string) map[config.SelectedModelType]config.SelectedModel {
	if value == "" {
		return nil
	}
	var models map[config.SelectedModelType]config.SelectedModel
	if err := json.Unmarshal([]byte(value), &models); err != nil {
		return nil
	}
	return models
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
	startupToken   string
	startupDone    bool
)

// CaptureStartup records the inherited environment and removes the
// variables a reload passes from the process, keeping their values for
// StartupHandoffPath and StartupPassed.
func CaptureStartup() {
	env := os.Environ()
	handoff := os.Getenv(EnvHandoff)
	passed := Passed{InstanceID: os.Getenv(EnvInstanceID), Models: passedModels(os.Getenv(EnvModels))}
	passed.LockFD, _ = strconv.Atoi(os.Getenv(EnvLockFD))
	token := os.Getenv(EnvResumeToken)

	startupMu.Lock()
	startupEnv = withoutPassed(env)
	startupHandoff = handoff
	startupPassed = passed
	startupToken = token
	startupDone = true
	startupMu.Unlock()

	// Children (MCP servers, jobs) inherit StartupEnv or the live
	// environment, so neither may carry what a reload passed.
	for _, name := range passedVars {
		_ = os.Unsetenv(name)
	}
}

var passedVars = []string{EnvHandoff, EnvInstanceID, EnvLockFD, EnvModels, EnvResumeToken}

// StartupResumeToken returns the Program Resume token this process
// inherited, captured by CaptureStartup; "" when there was none.
func StartupResumeToken() string {
	startupMu.RLock()
	defer startupMu.RUnlock()
	return startupToken
}

// ResumeTokenEnv is the environment entry that passes the inherited Program
// Resume token to an Anvil window replacing this one, or nil when there is
// none.
func ResumeTokenEnv() []string {
	if token := StartupResumeToken(); token != "" {
		return []string{EnvResumeToken + "=" + token}
	}
	return nil
}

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
