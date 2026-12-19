package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

const hostStartTimeout = 15 * time.Second

type hostSpawn struct {
	executable string
	dir        string
	dataDir    string
	debug      bool
	environ    []string
	chief      *chiefSpawn
	starts     *hostStarts
	// noStart attaches only to a running host, for a caller mayStartHost
	// refuses.
	noStart bool
}

var hostEnvDrop = []string{
	"HERDR_", "ANVIL_RELOAD_", "ANVIL_ROOT_SESSION_ID=", "ANVIL_STANDALONE=",
	"TMUX_PANE=", "WEZTERM_PANE=", "KITTY_WINDOW_ID=", "ITERM_SESSION_ID=", "TERM_SESSION_ID=",
}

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
	c := exec.CommandContext(context.Background(), spawn.executable, args...)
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
	var ready atomic.Bool
	exited := make(chan error, 1)
	go func() {
		err := c.Wait()
		_ = logFile.Close()
		if spawn.starts != nil {
			spawn.starts.exited(startedAt, err, ready.Load())
		}
		exited <- err
	}()
	return hosts.Started{
		Exited: exited,
		Kill:   func() { _ = c.Process.Kill() },
		Ready:  func() { ready.Store(true) },
	}, nil
}

// hostsEnabled reports whether a window of executable exe runs as a host
// client. A go run build can't, since anvil serve refuses one.
func hostsEnabled(standalone bool, exe string) bool {
	return runtime.GOOS != "windows" && !standalone && os.Getenv("ANVIL_STANDALONE") != "1" && !reload.IsGoRunPath(exe)
}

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

func hostExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find this executable: %w", err)
	}
	return resolveExecutable(exe), nil
}

// resolveExecutable is the path of exe that names its host in hosts.Key.
func resolveExecutable(exe string) string {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

func ensureHost(ctx context.Context, spawn hostSpawn) (api.Endpoint, error) {
	opts := spawn.ensureOptions(!spawn.noStart)
	ep, err := hosts.Ensure(ctx, opts)
	if err != nil {
		return api.Endpoint{}, fmt.Errorf("reach the Anvil host for %s (log: %s): %w",
			spawn.dir, filepath.Join(opts.RunDir, opts.Key+".start.log"), err)
	}
	return ep, nil
}

// ensureOptions finds the host spawn would start, the chief host when it
// has chief settings, and starts it only when mayStart.
func (s hostSpawn) ensureOptions(mayStart bool) hosts.EnsureOptions {
	dataDir := config.GlobalDataDir()
	opts := hosts.EnsureOptions{RunDir: apiserver.RunDir(dataDir), Timeout: hostStartTimeout}
	if s.chief != nil {
		opts.Key = hosts.ChiefKey
		opts.Verify = func(ep api.Endpoint, ready bool) error { return vetChiefHost(dataDir, s, ep, ready) }
	} else {
		opts.Key = hosts.Key(s.executable, s.dataDir, s.dir)
		opts.Dir = s.dir
	}
	if mayStart {
		logPath := filepath.Join(opts.RunDir, opts.Key+".start.log")
		opts.Start = func() (hosts.Started, error) { return startHost(s, logPath) }
	}
	return opts
}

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
		noStart: !mayStartHost(cmd),
	}
	host, err := chooseClientHost(cmd.Context(), cmd.ErrOrStderr(), spawn, sessionID)
	if err != nil {
		return err
	}
	runDir := apiserver.RunDir(config.GlobalDataDir())
	ep, locator, err := supervisedHost(cmd, runDir, host.key, host.first, host.again, starts)
	if err != nil {
		return err
	}
	return runAttached(cmd, ep, attachedRun{
		sessionID: sessionID, continueLast: continueLast, dataDir: dataDir, debug: debug, locate: locator.locate,
	})
}

func supervisedHost(cmd *cobra.Command, runDir, key string, first, again func(context.Context) (api.Endpoint, error), starts *hostStarts) (api.Endpoint, *hostLocator, error) {
	logPath := filepath.Join(runDir, key+".start.log")
	if ep, err := hosts.ReadEndpoint(runDir, key); err == nil && (ep.State == api.HostRestarting || ep.State == api.HostStopping) && hosts.Running(runDir, key) {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Waiting for the Anvil host to restart…")
	}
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
