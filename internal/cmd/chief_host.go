package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

type chiefSpawn struct {
	fresh     bool
	moveTo    string
	herdrPane string
}

func (s chiefSpawn) serveArgs() []string {
	args := []string{"serve", "--chief"}
	if s.fresh {
		args = append(args, "--fresh")
	}
	if s.moveTo != "" {
		args = append(args, "--cwd", s.moveTo)
	}
	if s.herdrPane != "" {
		args = append(args, "--herdr-pane", s.herdrPane)
	}
	return args
}

func ensureChiefHost(ctx context.Context, spawn hostSpawn) (api.Endpoint, error) {
	dataDir := config.GlobalDataDir()
	runDir := apiserver.RunDir(dataDir)
	logPath := filepath.Join(runDir, hosts.ChiefKey+".start.log")
	var refused error
	ep, err := hosts.Ensure(ctx, hosts.EnsureOptions{
		RunDir:  runDir,
		Key:     hosts.ChiefKey,
		Timeout: hostStartTimeout,
		Start: func() (hosts.Started, error) {
			return startHost(spawn, logPath)
		},
		Verify: func(ep api.Endpoint, ready bool) error {
			refused = vetChiefHost(dataDir, spawn, ep, ready)
			return refused
		},
	})
	if refused != nil {
		return api.Endpoint{}, refused
	}
	if err != nil {
		return api.Endpoint{}, fmt.Errorf("reach the chief host (log: %s): %w", logPath, err)
	}
	return ep, nil
}

func reachChiefHost(ctx context.Context, spawn hostSpawn, mayStart bool) (api.Endpoint, error) {
	if mayStart {
		return ensureChiefHost(ctx, spawn)
	}
	dataDir := config.GlobalDataDir()
	ep, err := hosts.Ensure(ctx, hosts.EnsureOptions{
		RunDir:  apiserver.RunDir(dataDir),
		Key:     hosts.ChiefKey,
		Timeout: hostStartTimeout,
		Verify: func(ep api.Endpoint, ready bool) error {
			return vetChiefHost(dataDir, spawn, ep, ready)
		},
	})
	if errors.Is(err, hosts.ErrNoHost) {
		return api.Endpoint{}, errors.New("no chief host runs; run anvil --chief from a terminal to start one")
	}
	return ep, err
}

func vetChiefHost(dataDir string, spawn hostSpawn, ep api.Endpoint, ready bool) error {
	holderPath := filepath.Join(dataDir, "chief.json")
	holder, _ := readChiefHolder(holderPath)
	if !ready || ep.Executable != spawn.executable || ep.PID != holder.Pid {
		return chiefRunning(holderPath)
	}
	if spawn.chief.fresh {
		return errors.New("can't start a fresh chief while the chief host runs; stop it first with " + stopChiefHost)
	}
	if spawn.chief.moveTo != "" && spawn.chief.moveTo != ep.WorkingDir {
		return fmt.Errorf("can't move the chief to %s while the chief host runs in %s; stop it first with %s",
			spawn.chief.moveTo, ep.WorkingDir, stopChiefHost)
	}
	return nil
}

const stopChiefHost = "anvil hosts stop chief"

func runChiefHostClient(cmd *cobra.Command, f chiefFlags) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	exe, err := hostExecutable()
	if err != nil {
		return err
	}
	spawn := chiefSpawn{fresh: f.fresh, herdrPane: os.Getenv("HERDR_PANE_ID")}
	if f.cwd != "" {
		if info, err := os.Stat(f.cwd); err != nil || !info.IsDir() {
			return fmt.Errorf("can't move the chief to %s: not a directory", f.cwd)
		}
		if spawn.moveTo, err = hostDir(f.cwd); err != nil {
			return err
		}
	}
	debug, _ := cmd.Flags().GetBool("debug")
	dataDir := absDataDir(cmd)
	starts := newHostStarts(time.Now)
	host := hostSpawn{
		executable: exe, dir: cwd, dataDir: dataDir, debug: debug, environ: os.Environ(), chief: &spawn, starts: starts,
	}
	restart := host
	restart.chief = &chiefSpawn{herdrPane: spawn.herdrPane}
	first := func(ctx context.Context) (api.Endpoint, error) { return ensureChiefHost(ctx, host) }
	again := func(ctx context.Context) (api.Endpoint, error) { return ensureChiefHost(ctx, restart) }
	runDir := apiserver.RunDir(config.GlobalDataDir())
	ep, locator, err := supervisedHost(cmd, runDir, hosts.ChiefKey, first, again, starts)
	if err != nil {
		return err
	}
	var sessionID string
	if len(ep.ChiefSessionIDs) > 0 {
		sessionID = ep.ChiefSessionIDs[0]
	}
	return runAttached(cmd, ep, attachedRun{sessionID: sessionID, dataDir: dataDir, debug: debug, locate: locator.locate})
}
