package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/Broderick-Westrope/anvil/internal/version"
)

// recoveryCloser is the part of *recovery.Tracker that a reload uses.
type recoveryCloser interface {
	Close(clean bool) error
}

// reloadDeps is what finishReload needs from the exiting process.
type reloadDeps struct {
	out     io.Writer
	tracker recoveryCloser // Nil when session recovery is disabled.
	cleanup func()
	// releaseChief, set in a chief window, releases the chief lease, which
	// the new process takes before this one exits on Windows.
	releaseChief func()
	// passChief, set in a chief window, readies the chief lease for the
	// new process instead; where there's no exec to pass it across it
	// fails with errors.ErrUnsupported and the lease is released.
	passChief func() (uintptr, error)
	// instanceID is the instance the new process carries on as, so the
	// turns its drain stopped stay this instance's; keepInstance, when
	// set, leaves it registered.
	instanceID   string
	keepInstance func()
	// standalone keeps the new process standalone where hosts are on.
	standalone bool
	exec       func(exe string, args, env []string) error
	workDir    string
	dataDir    string
	debug      bool
	chief      bool
	now        func() time.Time
}

// hintTimeLayout stamps the resume instructions printed on exit, so a
// scrollback with several of them shows which came when.
const hintTimeLayout = "2006-01-02 15:04:05 MST"

func hintTimestamp(t time.Time) string {
	return "[" + t.Format(hintTimeLayout) + "] "
}

// finishReload replaces this process with req.Exe once the TUI has exited.
// It prints the resume command first, so the terminal still shows it if
// the new process fails to start.
func finishReload(req *ui.ReloadRequest, deps reloadDeps) error {
	args := reload.Args(reload.Options{
		SessionID: req.SessionID,
		WorkDir:   deps.workDir,
		DataDir:   deps.dataDir,
		Debug:     deps.debug,
		Yolo:      req.Yolo,
		Chief:     deps.chief,
	})
	if deps.standalone {
		args = append(args, "--standalone")
	}
	// The trailing blank line separates this block from whatever the next
	// process prints when it exits.
	_, _ = fmt.Fprintf(deps.out,
		"%sReloading anvil… if it doesn't come back, resume with:\n  %s=%s %s %s\n\n",
		hintTimestamp(deps.now()),
		reload.EnvHandoff, reload.ShellQuote([]string{req.HandoffPath}),
		reload.ShellQuote([]string{req.Exe}), reload.ShellQuote(args))

	// Recovery records are per process, so this one would resurface once
	// the new process exits cleanly. The printed command and the retained
	// handoff cover a failed start instead.
	if deps.tracker != nil {
		if err := deps.tracker.Close(true); err != nil {
			slog.Error("Failed to close session recovery record", "error", err)
		}
	}
	if deps.keepInstance != nil {
		deps.keepInstance()
	}
	deps.cleanup()
	lockFD, err := passOrReleaseChief(deps)
	if err != nil {
		_, _ = fmt.Fprintf(deps.out, "Reload failed: %v\n", err)
		return err
	}

	env := append(reload.StartupEnv(), reload.EnvHandoff+"="+req.HandoffPath)
	if deps.instanceID != "" {
		env = append(env, reload.PassEnv(reload.Passed{InstanceID: deps.instanceID, LockFD: lockFD})...)
	}
	if err := deps.exec(req.Exe, args, env); err != nil {
		_, _ = fmt.Fprintf(deps.out, "Reload failed: %v\n", err)
		return err
	}
	return nil
}

// passOrReleaseChief passes the chief lease to the new process, after
// shutdown so no child started during it inherits the lease, or releases
// it where it can't be passed. It returns the passed descriptor, 0 when
// none.
func passOrReleaseChief(deps reloadDeps) (int, error) {
	if deps.passChief != nil {
		fd, err := deps.passChief()
		if err == nil {
			return int(fd), nil
		}
		if !errors.Is(err, errors.ErrUnsupported) {
			return 0, err
		}
	}
	if deps.releaseChief != nil {
		deps.releaseChief()
	}
	return 0, nil
}

// handoffPermissions is the part of the workspace a handoff restores.
type handoffPermissions interface {
	PermissionBouncerConfigured() bool
	PermissionSetBouncerMode(mode permission.BouncerMode)
}

// handoffReceiver is the part of the UI model a handoff restores.
type handoffReceiver interface {
	SetReloadHandoff(draft string, parked map[string][]reload.ParkedItem, notice string, ack func())
}

// parkedSubmitter sends a handoff's parked prompts on and returns the ones
// it didn't send.
type parkedSubmitter func(parked map[string][]reload.ParkedItem) map[string][]reload.ParkedItem

// applyStartupHandoff restores the state a reloading process left at path,
// if it was for sessionID. Any problem is logged and startup continues.
// The yolo level arrives by flag instead. submit, when set, sends the parked
// prompts on, and the UI keeps only what it didn't send.
func applyStartupHandoff(dir, path, sessionID string, perms handoffPermissions, model handoffReceiver, submit parkedSubmitter) {
	if path == "" {
		return
	}
	h, err := reload.Load(dir, path)
	if err != nil {
		slog.Warn("Ignoring reload handoff", "path", path, "error", err)
		return
	}
	if h.SessionID != sessionID {
		slog.Warn("Ignoring reload handoff for another session", "path", path, "handoff_session", h.SessionID, "session", sessionID)
		return
	}
	if h.BouncerMode != "" && perms.PermissionBouncerConfigured() {
		perms.PermissionSetBouncerMode(permission.BouncerMode(h.BouncerMode))
	}
	parked := h.Parked
	if submit != nil {
		parked = submit(parked)
	}
	model.SetReloadHandoff(h.Draft, parked, reloadNotice(h.FromVersion, version.Version), func() {
		if err := reload.Remove(dir, path); err != nil {
			slog.Warn("Failed to remove reload handoff", "path", path, "error", err)
		}
	})
}

// reloadNotice describes a completed reload. Dev builds of different code
// can share a version string, so an unchanged version is called out rather
// than shown as "vX → vX".
func reloadNotice(from, to string) string {
	if from == to {
		return "Reloaded " + to + " (same version)"
	}
	return "Reloaded " + from + " → " + to
}

// restoreStartupHandoff restores the handoff this process was started
// with, if any, after sweeping away stale ones. See applyStartupHandoff.
func restoreStartupHandoff(sessionID string, perms handoffPermissions, model handoffReceiver, submit parkedSubmitter) {
	dir := reload.Dir(config.GlobalDataDir())
	reload.Sweep(dir, time.Now())
	applyStartupHandoff(dir, reload.StartupHandoffPath(), sessionID, perms, model, submit)
}

// resumeAfterReload resumes what the reload that exec'd this window
// carried: the turns its drain stopped and the prompts it queued.
func resumeAfterReload(ctx context.Context, a *app.App) {
	if err := a.ResumeAfterRestart(ctx); err != nil {
		slog.Error("Failed to resume everything the reload carried", "error", err)
	}
}
