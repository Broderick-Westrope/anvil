package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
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
		version.PinExecutable()
		exe, err := hostExecutable()
		if err != nil {
			return err
		}
		if err := refuseGoRunHost(exe); err != nil {
			return err
		}
		runDir := apiserver.RunDir(config.GlobalDataDir())
		passed := reload.StartupPassed()
		claim, err := claimHost(cmd, runDir, exe, passed.LockFD)
		if err != nil {
			return err
		}
		defer claim.release()
		token := jobstore.SelfStartToken
		envDigest := hosts.EnvDigest(os.Environ())
		dirID, err := hosts.DirID(claim.dir)
		if err != nil {
			return err
		}
		start := startFrom(passed)
		if err := hosts.WriteEndpoint(runDir, api.Endpoint{
			PID: os.Getpid(), Key: claim.key, Executable: exe, StartToken: token,
			WorkingDir: claim.dir, State: start.state, BuildID: version.BuildID(), Protocol: api.Protocol,
			EnvDigest: envDigest, DirID: dirID,
		}); err != nil {
			return err
		}
		defer hosts.RemoveEndpoint(runDir, claim.key)

		checkDir, dirGone := hosts.DirGuard(claim.dir, dirID)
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
		if err := applyBouncerFlag(cmd, "bouncer", appWs); err != nil {
			return err
		}
		a := appWs.App()

		ctx, cancel := context.WithCancel(cmd.Context())
		defer cancel()
		signals, stopSignals := hostSignals()
		defer stopSignals()
		asked := make(chan struct{}, 1)
		var listening *apiserver.Listening
		listened := make(chan struct{})
		restarter := newHostRestart(ctx, claim, absDataDir(cmd), a, func(s api.HostState) {
			<-listened
			listening.SetState(s)
		})
		srv := apiserver.New(ctx, appWs, version.BuildID())
		modes, err := hostModesFor(cmd, appWs, srv.Clients)
		if err != nil {
			return err
		}
		l, err := hostOpen{
			recover: func(ctx context.Context) { resumeHost(ctx, a, claim.dir, start.resume) },
			wake: func() {
				a.EnableHostWakes(claim.dir)
				a.EnableJobWake()
			},
			listen: func() (*apiserver.Listening, error) {
				return srv.ListenHost(config.GlobalDataDir(), apiserver.HostOptions{
					Key: claim.key, Executable: exe, StartToken: token, EnvDigest: envDigest, DirID: dirID, OnPanes: claim.onPanes,
					OnStop: func() {
						select {
						case asked <- struct{}{}:
						default:
						}
					},
					Reload: restarter.start,
				})
			},
		}.run(ctx)
		if err != nil {
			return err
		}
		listening = l
		close(listened)
		slog.Info("Serving as the host", "dir", claim.dir, "key", claim.key, "socket", l.Endpoint.Socket)
		releaseIdleMemory(ctx)
		go func() {
			polls := time.NewTicker(hosts.UpdatePoll)
			defer polls.Stop()
			checks := time.NewTicker(hosts.UpdateCheck)
			defer checks.Stop()
			w := hostUpdateWatch(exe, version.BuildID(), restarter, a.BusyForRestart, srv.SetUpdateReady, srv.SetUpdateFailed, srv.LastInput)
			w.Polls = polls.C
			w.Checks = checks.C
			w.Run(ctx)
		}()
		go func() {
			ticker := time.NewTicker(hostModesTick)
			defer ticker.Stop()
			modes.watch(ctx, ticker.C)
		}()
		watched := make(chan hosts.StopReason, 1)
		go func() {
			ticker := time.NewTicker(hosts.WatchInterval)
			defer ticker.Stop()
			watched <- hosts.Watch{
				Ticks:    ticker.C,
				Idle:     func() bool { return hostIdle(restarter.idle(), srv.Clients(), func() bool { return a.HasWork(ctx) }) },
				CheckDir: checkDir,
			}.Run(ctx)
		}()
		return hostLoop{
			events: hostEvents{
				signals: signals, asked: asked, watched: watched, dirGone: dirGone, ready: restarter.ready, done: cmd.Context().Done(),
			},
			restart: restarter, l: l, app: a, dir: claim.dir, drainFor: drainFor,
			exec: func(next restartTarget) error {
				return hostExec{
					buildID:    version.FileBuildID,
					instanceID: a.InstanceID(),
					args:       append(hostRestartArgs(cmd, claim, modes.yolo, modes.bouncer), modes.windowArgs()...),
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

// carriedStart is how a process starts from what a restart or reload passed
// it: one passed an instance resumes the turns that instance carried, and a
// host says it's restarting until it listens.
type carriedStart struct {
	resume bool
	state  api.HostState
}

func startFrom(passed reload.Passed) carriedStart {
	if passed.InstanceID == "" {
		return carriedStart{state: api.HostStarting}
	}
	return carriedStart{resume: true, state: api.HostRestarting}
}

// hostIdle reports whether a host has nothing to stay up for: no restart
// under way, no client attached and no work. It asks for work last, as that
// reads the database.
func hostIdle(restartIdle bool, clients int, hasWork func() bool) bool {
	return restartIdle && clients == 0 && !hasWork()
}

func refuseGoRunHost(exe string) error {
	if reload.IsGoRunPath(exe) {
		return errors.New("a host can't run from a go run build; run standalone instead")
	}
	return nil
}

func hostSignals() (<-chan os.Signal, func()) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, os.Interrupt)
	// Catching SIGHUP rather than ignoring it lets children start with the
	// default action; signal never blocks on the full, unread channel.
	hangups := make(chan os.Signal, 1)
	signal.Notify(hangups, syscall.SIGHUP)
	return signals, func() {
		signal.Stop(signals)
		signal.Stop(hangups)
	}
}

func newHostRestart(ctx context.Context, claim hostClaim, dataDir string, a *app.App, setState func(api.HostState)) *hostRestart {
	return &hostRestart{
		ctx: ctx, workDir: claim.dir, dataDir: dataDir, key: claim.key, instanceID: a.InstanceID(),
		executable: reload.Executable, buildID: version.FileBuildID, preflight: reload.Preflight, canHost: checkHost,
		drain: func(ctx context.Context) error {
			return a.Drain(ctx, agent.DefaultDrainDeadline, agent.DrainOptions{})
		},
		resume:   a.ResumeAfterRestart,
		setState: setState,
		ready:    make(chan restartTarget, 1),
	}
}

// hostOpen starts a host in the order that keeps its restored work first
// in line: the carried and stranded work is admitted before wakes can
// submit, and clients reach the host only once it listens and its endpoint
// turns ready.
type hostOpen struct {
	recover func(ctx context.Context)
	wake    func()
	listen  func() (*apiserver.Listening, error)
}

func (o hostOpen) run(ctx context.Context) (*apiserver.Listening, error) {
	o.recover(ctx)
	o.wake()
	return o.listen()
}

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

type hostClaim struct {
	key, dir       string
	chiefSessionID string
	release        func()
	pass           func() (uintptr, error)
	onPanes        func(panes []string)
}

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
	serveCmd.Flags().String("window-yolo", "", "The yolo level the attached windows set, which a restarting host carries until they leave")
	_ = serveCmd.Flags().MarkHidden("window-yolo")
	serveCmd.Flags().String("window-bouncer", "", "The bouncer mode the attached windows set, which a restarting host carries until they leave")
	_ = serveCmd.Flags().MarkHidden("window-bouncer")
	serveCmd.Flags().StringP("yolo", "y", "", "Permission bypass level for the host: --yolo (standard), --yolo=full, or --yolo=false; overrides the yolo config default")
	serveCmd.Flags().Lookup("yolo").NoOptDefVal = "true"
}

func applyBouncerFlag(cmd *cobra.Command, flag string, perms handoffPermissions) error {
	mode, _ := cmd.Flags().GetString(flag)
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

type hostEvents struct {
	signals <-chan os.Signal
	asked   <-chan struct{}
	watched <-chan hosts.StopReason
	dirGone <-chan struct{}
	ready   <-chan restartTarget
	done    <-chan struct{}
}

type hostEnd struct {
	reason  hosts.StopReason
	restart *restartTarget
}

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
	h.restart.stop()
	ctx := context.WithoutCancel(h.restart.ctx)
	if end.reason == hosts.StopDirGone {
		return abandonHost(ctx, h.l, h.app, "the directory "+h.dir+" was removed or replaced")
	}
	return stopHost(ctx, h.l, h.app, h.drainFor(end.reason))
}

func checkHost(ctx context.Context, exe string) error {
	return reload.CheckHost(ctx, exe, restart.CarryFormat)
}
