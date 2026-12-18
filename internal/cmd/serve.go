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
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the headless host for a working directory",
	Long: `Run every session of one working directory in this process, with no TUI,
serving them over the anvil serve contract. A bare anvil starts one unless
run with --standalone and attaches to it; there is rarely a reason to run it
by hand.
With --chief it runs the chief host instead, holding the chief lease, in the
chief session's directory.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if check, _ := cmd.Flags().GetBool("check"); check {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), restart.CarryFormat)
			return err
		}
		// Before anything slow, so an install during startup isn't taken
		// for the build this host runs.
		version.PinExecutable()
		exe, err := hostExecutable()
		if err != nil {
			return err
		}
		if strings.Contains(exe, string(filepath.Separator)+"go-build") {
			return errors.New("a host can't run from a go run build; run standalone instead")
		}
		runDir := apiserver.RunDir(config.GlobalDataDir())
		passed := reload.StartupPassed()
		claim, err := claimHost(cmd, runDir, exe, passed.LockFD)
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
		// A host a restart exec'd still says restarting until it serves,
		// so clients wait for it rather than give up on it.
		state := api.HostStarting
		if passed.InstanceID != "" {
			state = api.HostRestarting
		}
		if err := hosts.WriteEndpoint(runDir, api.Endpoint{
			PID: os.Getpid(), Key: key, Executable: exe, StartToken: token,
			WorkingDir: dir, State: state, BuildID: version.BuildID(), Protocol: api.Protocol,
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
		cleanup = sync.OnceFunc(cleanup)
		defer cleanup()
		appWs, ok := ws.(*workspace.AppWorkspace)
		if !ok {
			return errors.New("anvil serve needs an in-process workspace")
		}
		if err := applyBouncerFlag(cmd, appWs); err != nil {
			return err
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
		var listening atomic.Pointer[apiserver.Listening]
		restart := newHostRestart(ctx, dir, absDataDir(cmd), a, func(s api.HostState) { listening.Load().SetState(s) })
		srv := apiserver.New(ctx, appWs, version.BuildID())
		l, err := srv.ListenHost(config.GlobalDataDir(), apiserver.HostOptions{
			Key: key, Executable: exe, StartToken: token, EnvDigest: envDigest, DirID: dirID, OnPanes: claim.onPanes,
			OnStop: func() {
				select {
				case asked <- struct{}{}:
				default:
				}
			},
			Reload: restart.start,
		})
		if err != nil {
			return err
		}
		listening.Store(l)
		slog.Info("Serving as the host", "dir", dir, "key", key, "socket", l.Endpoint.Socket)
		resumeHost(ctx, a, dir, passed.InstanceID != "")
		releaseIdleMemory(ctx)
		go func() {
			polls := time.NewTicker(hosts.UpdatePoll)
			defer polls.Stop()
			checks := time.NewTicker(hosts.UpdateCheck)
			defer checks.Stop()
			w := hostUpdateWatch(exe, version.BuildID(), restart, a.BusyForRestart, srv.SetUpdateReady, srv.SetUpdateFailed, srv.LastInput)
			w.Polls = polls.C
			w.Checks = checks.C
			w.Run(ctx)
		}()
		watched := make(chan hosts.StopReason, 1)
		go func() {
			ticker := time.NewTicker(hosts.WatchInterval)
			defer ticker.Stop()
			watched <- hosts.Watch{
				Ticks:    ticker.C,
				Idle:     func() bool { return restart.idle() && srv.Clients() == 0 && !a.HasWork(ctx) },
				CheckDir: checkDir,
			}.Run(ctx)
		}()
		return hostLoop{
			events: hostEvents{
				signals: signals, asked: asked, watched: watched, dirGone: dirGone, ready: restart.ready, done: cmd.Context().Done(),
			},
			restart: restart, l: l, app: a, dir: dir, drainFor: drainFor,
			exec: func(next restartTarget) error {
				return hostExec{
					buildID:    version.FileBuildID,
					instanceID: a.InstanceID(),
					args:       hostRestartArgs(cmd, claim, appWs.PermissionYoloLevel(), hostBouncerMode(appWs)),
					keep:       a.KeepInstance,
					closeServe: l.StopServing,
					shutdown:   cleanup,
					pass:       claim.pass,
					exec:       execAnvil,
				}.run(next)
			},
		}.run()
	},
}

// newHostRestart is the restart a host runs for instance.reload, draining
// with the default deadline.
func newHostRestart(ctx context.Context, dir, dataDir string, a *app.App, setState func(api.HostState)) *hostRestart {
	return &hostRestart{
		ctx: ctx, workDir: dir, dataDir: dataDir,
		executable: reload.Executable, buildID: version.FileBuildID, preflight: reload.Preflight, canHost: checkHost,
		drain: func(ctx context.Context) error {
			return a.Drain(ctx, agent.DefaultDrainDeadline, agent.DrainOptions{})
		},
		resume:   a.ResumeAfterRestart,
		setState: setState,
		ready:    make(chan restartTarget, 1),
	}
}

// resumeHost resumes what this host's own restart carried, when a restart
// exec'd it, and what exited processes left for its directory.
func resumeHost(ctx context.Context, a *app.App, dir string, restarted bool) {
	if restarted {
		if err := a.ResumeAfterRestart(ctx); err != nil {
			slog.Error("Failed to resume everything the restart carried", "error", err)
		}
	}
	if err := a.ResumeStranded(ctx, dir); err != nil {
		slog.Error("Failed to resume what exited Anvil processes left for this host", "error", err)
	}
}

// hostRestartArgs are the arguments that start this host again after a
// restart's exec: the same directory, or the chief, with the yolo level
// it has now, since modes are per host.
func hostRestartArgs(cmd *cobra.Command, claim hostClaim, yolo config.YoloLevel, bouncer permission.BouncerMode) []string {
	debug, _ := cmd.Flags().GetBool("debug")
	opts := reload.Options{WorkDir: claim.dir, DataDir: absDataDir(cmd), Debug: debug, Yolo: yolo, Chief: claim.key == hosts.ChiefKey}
	args := append([]string{"serve"}, reload.Args(opts)...)
	if bouncer != "" {
		args = append(args, "--bouncer", string(bouncer))
	}
	if pane, _ := cmd.Flags().GetString("herdr-pane"); opts.Chief && pane != "" {
		args = append(args, "--herdr-pane", pane)
	}
	return args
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
	serveCmd.Flags().Bool("check", false, "Print this build's carry format and exit: a restart runs it to tell a build that can host and carry its turns from an older one")
	_ = serveCmd.Flags().MarkHidden("check")
	serveCmd.Flags().String("bouncer", "", "The bouncer mode a restarting host carries into its replacement")
	_ = serveCmd.Flags().MarkHidden("bouncer")
	serveCmd.Flags().StringP("yolo", "y", "", "Permission bypass level for the host: --yolo (standard), --yolo=full, or --yolo=false; overrides the yolo config default")
	serveCmd.Flags().Lookup("yolo").NoOptDefVal = "true"
}

// applyBouncerFlag sets the bouncer mode a restart passed with --bouncer,
// when the host has a bouncer.
func applyBouncerFlag(cmd *cobra.Command, perms handoffPermissions) error {
	mode, _ := cmd.Flags().GetString("bouncer")
	if mode == "" || !perms.PermissionBouncerConfigured() {
		return nil
	}
	switch m := permission.BouncerMode(mode); m {
	case permission.BouncerOff, permission.BouncerShadow, permission.BouncerEnforce:
		perms.PermissionSetBouncerMode(m)
		return nil
	}
	return fmt.Errorf("unknown bouncer mode %q", mode)
}

// hostBouncerMode is the host's bouncer mode now, or "" without a bouncer.
func hostBouncerMode(ws *workspace.AppWorkspace) permission.BouncerMode {
	if !ws.PermissionBouncerConfigured() {
		return ""
	}
	return ws.PermissionBouncerMode()
}

// hostEvents are what ends a host: a stop for some reason, or its restart
// once drained.
type hostEvents struct {
	signals <-chan os.Signal
	asked   <-chan struct{}
	watched <-chan hosts.StopReason
	dirGone <-chan struct{}
	ready   <-chan restartTarget
	// done is the command's context ending.
	done <-chan struct{}
}

// hostEnd is how a host ends: by stopping for reason, or by restarting
// onto restart when it's set.
type hostEnd struct {
	reason  hosts.StopReason
	restart *restartTarget
}

// await waits for the host to end. A stop that fires along with a
// finished restart wins, since a host told to stop must not exec only to
// be killed while it resumes.
func (e hostEvents) await() hostEnd {
	select {
	case next := <-e.ready:
		if reason, ok := e.stopNow(); ok {
			return hostEnd{reason: reason}
		}
		return hostEnd{restart: &next}
	case <-e.signals:
		return hostEnd{reason: hosts.StopSignal}
	case <-e.asked:
		return hostEnd{reason: hosts.StopAsked}
	case reason := <-e.watched:
		return hostEnd{reason: reason}
	case <-e.dirGone:
		return hostEnd{reason: hosts.StopDirGone}
	case <-e.done:
		return hostEnd{reason: hosts.StopSignal}
	}
}

// stopNow reports a stop that has already fired, without waiting.
func (e hostEvents) stopNow() (hosts.StopReason, bool) {
	select {
	case <-e.signals:
		return hosts.StopSignal, true
	case <-e.asked:
		return hosts.StopAsked, true
	case reason := <-e.watched:
		return reason, true
	case <-e.dirGone:
		return hosts.StopDirGone, true
	case <-e.done:
		return hosts.StopSignal, true
	default:
		return "", false
	}
}

// hostLoop is how a serving host ends: it waits for its events, then
// restarts in place through exec or stops, draining as drainFor says.
type hostLoop struct {
	events   hostEvents
	restart  *hostRestart
	l        *apiserver.Listening
	app      *app.App
	dir      string
	drainFor func(hosts.StopReason) hostDrain
	exec     func(restartTarget) error
}

func (h hostLoop) run() error {
	end := h.events.await()
	if next := end.restart; next != nil {
		slog.Info("Restarting the host in place", "dir", h.dir, "executable", next.exe)
		return h.exec(*next)
	}
	slog.Info("Stopping the host", "dir", h.dir, "reason", end.reason)
	// A restart draining now leaves its drain to this stop, whose own
	// deadline tightens it rather than draining twice.
	h.restart.stop()
	ctx := context.WithoutCancel(h.restart.ctx)
	if end.reason == hosts.StopDirGone {
		return abandonHost(ctx, h.l, h.app, "the directory "+h.dir+" was removed or replaced")
	}
	return stopHost(ctx, h.l, h.app, h.drainFor(end.reason))
}

// checkHost refuses a target that can't host or would misread what this
// build's drain carries.
func checkHost(ctx context.Context, exe string) error {
	return reload.CheckHost(ctx, exe, restart.CarryFormat)
}
