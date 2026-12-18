package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the headless host for a working directory",
	Long: `Run every session of one working directory in this process, with no TUI,
serving them over the anvil serve contract. A bare anvil starts one when
ANVIL_HOSTS=1 and attaches to it; there is rarely a reason to run it by hand.
With --chief it runs the chief host instead, holding the chief lease, in the
chief session's directory.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		exe, err := hostExecutable()
		if err != nil {
			return err
		}
		if strings.Contains(exe, string(filepath.Separator)+"go-build") {
			return errors.New("a host can't run from a go run build; run standalone instead")
		}
		runDir := apiserver.RunDir(config.GlobalDataDir())
		claim, err := claimHost(cmd, runDir, exe, reload.StartupPassed().LockFD)
		if err != nil {
			return err
		}
		defer claim.release()
		key := claim.key
		dir := claim.dir
		token, _ := jobstore.StartToken(os.Getpid())
		envDigest := hosts.EnvDigest(os.Environ())
		dirID, err := hosts.DirID(dir)
		if err != nil {
			return err
		}
		if err := hosts.WriteEndpoint(runDir, api.Endpoint{
			PID: os.Getpid(), Key: key, Executable: exe, StartToken: token,
			WorkingDir: dir, State: api.HostStarting, BuildID: version.BuildID(), Protocol: api.Protocol,
			EnvDigest: envDigest, DirID: dirID,
		}); err != nil {
			return err
		}
		defer hosts.RemoveEndpoint(runDir, key)

		dirGone := make(chan struct{}, 1)
		checkDir := func() error {
			err := hosts.CheckDir(dir, dirID)
			if err != nil {
				select {
				case dirGone <- struct{}{}:
				default:
				}
			}
			return err
		}
		ws, cleanup, err := setupLocalWorkspace(cmd, localSetup{chiefSessionID: claim.chiefSessionID, dirCheck: checkDir})
		if err != nil {
			return err
		}
		defer cleanup()
		appWs, ok := ws.(*workspace.AppWorkspace)
		if !ok {
			return errors.New("anvil serve needs an in-process workspace")
		}
		a := appWs.App()
		a.EnableHostWakes(dir)
		a.EnableJobWake()

		ctx, cancel := context.WithCancel(cmd.Context())
		defer cancel()
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, os.Interrupt)
		defer signal.Stop(signals)
		signal.Ignore(syscall.SIGHUP)
		asked := make(chan struct{}, 1)
		srv := apiserver.New(ctx, appWs, version.BuildID())
		l, err := srv.ListenHost(config.GlobalDataDir(), apiserver.HostOptions{
			Key: key, Executable: exe, StartToken: token, EnvDigest: envDigest, DirID: dirID, OnPanes: claim.onPanes,
			OnStop: func() {
				select {
				case asked <- struct{}{}:
				default:
				}
			},
		})
		if err != nil {
			return err
		}
		slog.Info("Serving as the host", "dir", dir, "key", key, "socket", l.Endpoint.Socket)
		releaseIdleMemory(ctx)
		watched := make(chan hosts.StopReason, 1)
		go func() {
			ticker := time.NewTicker(hosts.WatchInterval)
			defer ticker.Stop()
			watched <- hosts.Watch{
				Ticks:    ticker.C,
				Idle:     func() bool { return srv.Clients() == 0 && !a.HasWork(ctx) },
				CheckDir: checkDir,
			}.Run(ctx)
		}()
		var reason hosts.StopReason
		select {
		case <-signals:
			reason = hosts.StopSignal
		case <-asked:
			reason = hosts.StopAsked
		case reason = <-watched:
		case <-dirGone:
			reason = hosts.StopDirGone
		case <-cmd.Context().Done():
			reason = hosts.StopSignal
		}
		slog.Info("Stopping the host", "dir", dir, "reason", reason)
		if reason == hosts.StopDirGone {
			return abandonHost(context.WithoutCancel(ctx), l, a, "the directory "+dir+" was removed or replaced")
		}
		return stopHost(context.WithoutCancel(ctx), l, a, drainFor(reason))
	},
}

// hostClaim is a host's hold on its host lock: the chief lease for the
// chief host, run/host-<key>.lock for a plain one.
type hostClaim struct {
	key, dir       string
	chiefSessionID string
	release        func()
	// pass readies the host lock for the process a restart execs.
	pass func() (uintptr, error)
	// onPanes records the Herdr panes of the host's clients; nil for a
	// plain host.
	onPanes func(panes []string)
}

// claimHost takes the host lock and changes to the host's directory. The
// chief host takes the chief lease before resolving the chief session, and
// its --cwd moves that session rather than naming the host's directory. A
// host a restart exec'd adopts the lock its predecessor passed as passedFD
// instead (0 when none), since that lock never drops.
func claimHost(cmd *cobra.Command, runDir, exe string, passedFD int) (hostClaim, error) {
	f := chiefFlags{}
	f.chief, _ = cmd.Flags().GetBool("chief")
	f.fresh, _ = cmd.Flags().GetBool("fresh")
	if err := f.validate(); err != nil {
		return hostClaim{}, err
	}
	if f.chief {
		return claimChiefHost(cmd, f, passedFD)
	}
	cwd, err := ResolveCwd(cmd)
	if err != nil {
		return hostClaim{}, err
	}
	dir, err := hostDir(cwd)
	if err != nil {
		return hostClaim{}, err
	}
	key := hosts.Key(exe, absDataDir(cmd), dir)
	var held *lock.Held
	if passedFD != 0 {
		held, err = hosts.Adopt(runDir, key, passedFD)
	} else {
		held, err = hosts.Claim(runDir, key)
	}
	if err != nil {
		return hostClaim{}, fmt.Errorf("claim host %s for %s: %w", key, dir, err)
	}
	return hostClaim{key: key, dir: dir, release: held.Release, pass: held.Pass}, nil
}

func claimChiefHost(cmd *cobra.Command, f chiefFlags, passedFD int) (hostClaim, error) {
	f.cwd, _ = cmd.Flags().GetString("cwd")
	herdrPane, _ := cmd.Flags().GetString("herdr-pane")
	lease, sess, err := openChief(cmd.Context(), config.GlobalDataDir(), f, herdrPane, passedFD)
	if err != nil {
		return hostClaim{}, err
	}
	if err := cmd.Flags().Set("cwd", sess.WorkingDir); err != nil {
		lease.release()
		return hostClaim{}, err
	}
	if _, err := ResolveCwd(cmd); err != nil {
		lease.release()
		return hostClaim{}, fmt.Errorf("open the chief session's working directory %s (move it with anvil --chief --cwd <dir>): %w", sess.WorkingDir, err)
	}
	onPanes := func(panes []string) {
		if err := lease.recordClientPanes(panes); err != nil {
			slog.Warn("Failed to record the chief host's client panes", "error", err)
		}
	}
	return hostClaim{key: hosts.ChiefKey, dir: sess.WorkingDir, chiefSessionID: sess.ID, release: lease.release, pass: lease.held.Pass, onPanes: onPanes}, nil
}

func init() {
	serveCmd.Flags().Bool("chief", false, "Run the chief host, holding the chief lease")
	serveCmd.Flags().Bool("fresh", false, "With --chief, start a new chief session")
	serveCmd.Flags().String("herdr-pane", "", "The herdr pane of the client starting the chief host, recorded as the chief's holder")
	_ = serveCmd.Flags().MarkHidden("herdr-pane")
	serveCmd.Flags().StringP("yolo", "y", "", "Permission bypass level for the host: --yolo (standard), --yolo=full, or --yolo=false; overrides the yolo config default")
	serveCmd.Flags().Lookup("yolo").NoOptDefVal = "true"
}
