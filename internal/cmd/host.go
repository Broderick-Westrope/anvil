package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

// hostStartTimeout bounds how long a client waits for a host it started.
const hostStartTimeout = 15 * time.Second

// hostSpawn is what a client passes to the host it starts.
type hostSpawn struct {
	executable string
	dir        string
	dataDir    string
	debug      bool
	environ    []string
	// chief, when set, starts the chief host, and dir is only where it
	// starts.
	chief *chiefSpawn
	// starts, when set, counts the started host's failed start.
	starts *hostStarts
}

// hostEnvDrop lists the variables a host must not inherit from the client
// that starts it: the client's herdr pane, and state meant for one process.
var hostEnvDrop = []string{"HERDR_", "ANVIL_RELOAD_", "ANVIL_ROOT_SESSION_ID=", "ANVIL_STANDALONE="}

// hostCommand builds the `anvil serve` command a client starts.
func hostCommand(spawn hostSpawn) *exec.Cmd {
	args := []string{"serve", "--cwd", spawn.dir}
	if spawn.chief != nil {
		args = spawn.chief.serveArgs()
	}
	if spawn.dataDir != "" {
		args = append(args, "--data-dir", spawn.dataDir)
	}
	if spawn.debug {
		args = append(args, "--debug")
	}
	c := exec.Command(spawn.executable, args...) //nolint:gosec,noctx // the host outlives the client's context
	c.Dir = spawn.dir
	for _, kv := range spawn.environ {
		if !dropFromHost(kv) {
			c.Env = append(c.Env, kv)
		}
	}
	detach(c)
	return c
}

func dropFromHost(kv string) bool {
	for _, prefix := range hostEnvDrop {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

// startHost starts the host process, logging its output beside its run
// files, and reaps it when it exits, counting the exit with spawn.starts
// before Exited hears of it.
func startHost(spawn hostSpawn, logPath string) (hosts.Started, error) {
	c := hostCommand(spawn)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return hosts.Started{}, fmt.Errorf("open host start log: %w", err)
	}
	c.Stdout = logFile
	c.Stderr = logFile
	if err := c.Start(); err != nil {
		_ = logFile.Close()
		return hosts.Started{}, fmt.Errorf("start anvil serve: %w", err)
	}
	startedAt := time.Now()
	exited := make(chan error, 1)
	go func() {
		err := c.Wait()
		_ = logFile.Close()
		if spawn.starts != nil {
			spawn.starts.exited(startedAt)
		}
		exited <- err
	}()
	return hosts.Started{
		Exited: exited,
		Kill:   func() { _ = c.Process.Kill() },
	}, nil
}

// hostsEnabled reports whether a bare anvil should be a client of a host.
func hostsEnabled(standalone bool) bool {
	return runtime.GOOS != "windows" && !standalone &&
		os.Getenv("ANVIL_HOSTS") == "1" && os.Getenv("ANVIL_STANDALONE") != "1"
}

// hostDir is the directory a host is keyed by: absolute, symlinks resolved.
func hostDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", dir, err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return abs, nil
}

// hostExecutable is the resolved path of this binary, which hosts are
// keyed by so a worktree build never drives the installed host.
func hostExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find this executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, nil
}

// ensureHost returns the endpoint of the host for dir, starting one when
// none runs.
func ensureHost(ctx context.Context, spawn hostSpawn) (api.Endpoint, error) {
	runDir := apiserver.RunDir(config.GlobalDataDir())
	key := hosts.Key(spawn.executable, spawn.dataDir, spawn.dir)
	ep, err := hosts.Ensure(ctx, hosts.EnsureOptions{
		RunDir:  runDir,
		Key:     key,
		Timeout: hostStartTimeout,
		Start: func() (hosts.Started, error) {
			return startHost(spawn, filepath.Join(runDir, key+".start.log"))
		},
	})
	if err != nil {
		return api.Endpoint{}, fmt.Errorf("reach the Anvil host for %s (log: %s): %w",
			spawn.dir, filepath.Join(runDir, key+".start.log"), err)
	}
	return ep, nil
}

// runHostClient runs the TUI as a client of the host for the current
// directory, starting the host when none runs.
func runHostClient(cmd *cobra.Command, sessionID string, continueLast bool) error {
	cwd, err := ResolveCwd(cmd)
	if err != nil {
		return err
	}
	dir, err := hostDir(cwd)
	if err != nil {
		return err
	}
	exe, err := hostExecutable()
	if err != nil {
		return err
	}
	debug, _ := cmd.Flags().GetBool("debug")
	dataDir := absDataDir(cmd)
	starts := newHostStarts(time.Now)
	spawn := hostSpawn{
		executable: exe, dir: dir, dataDir: dataDir, debug: debug, environ: os.Environ(), starts: starts,
	}
	runDir := apiserver.RunDir(config.GlobalDataDir())
	key := hosts.Key(exe, dataDir, dir)
	ensure := func(ctx context.Context) (api.Endpoint, error) { return ensureHost(ctx, spawn) }
	ep, locator, err := supervisedHost(cmd, runDir, key, ensure, ensure, starts)
	if err != nil {
		return err
	}
	if warning := hosts.EnvWarning(ep, os.Environ()); warning != "" {
		slog.Warn("The host's environment differs from this client's", "warning", warning, "key", ep.Key)
	}
	return runAttached(cmd, ep, attachedRun{
		sessionID: sessionID, continueLast: continueLast, dataDir: dataDir, debug: debug, locate: locator.locate,
	})
}

// supervisedHost reaches the host for key at startup with first, offering
// standalone when it can't start, and returns the locator that finds it
// again with again when the attached stream ends.
func supervisedHost(cmd *cobra.Command, runDir, key string, first, again func(context.Context) (api.Endpoint, error), starts *hostStarts) (api.Endpoint, *hostLocator, error) {
	logPath := filepath.Join(runDir, key+".start.log")
	ep, err := hostReach{
		ensure: first, starts: starts, logPath: logPath, out: cmd.ErrOrStderr(),
		confirm: promptConfirm(cmd.InOrStdin(), cmd.ErrOrStderr()),
	}.reach(cmd.Context())
	if err != nil {
		return api.Endpoint{}, nil, err
	}
	return ep, &hostLocator{
		runDir: runDir, key: key, socket: ep.Socket, logPath: logPath, ensure: again, starts: starts,
	}, nil
}
