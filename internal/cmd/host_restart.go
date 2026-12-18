package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/reload"
)

// hostRestart restarts a host in place for instance.reload (upgrade
// design point 1): it checks the new binary before touching anything,
// drains, checks again if the binary changed meanwhile, and hands the
// checked binary to the host on ready to exec. A binary that fails its
// second check leaves the host resuming its own turns in place.
type hostRestart struct {
	// ctx is the host's lifetime, which the drain runs under.
	ctx              context.Context
	workDir, dataDir string
	executable       func() (string, error)
	buildID          func(path string) (string, error)
	preflight        func(ctx context.Context, exe, workDir, dataDir string) (string, error)
	canHost          func(ctx context.Context, exe string) error
	drain            func(ctx context.Context) error
	resume           func(ctx context.Context) error
	setState         func(api.HostState)
	// ready receives the binary to exec once the drain is done.
	ready chan restartTarget
	// running is set from an accepted start until the restart execs or
	// gives up.
	running atomic.Bool
	// mu orders a restart's end against stop; stopped is set by stop.
	mu      sync.Mutex
	stopped bool
}

// start checks the new binary and, once it passes, starts the restart and
// returns. A refusal is an *api.Error, and changes nothing.
func (r *hostRestart) start(ctx context.Context) error {
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return &api.Error{Reason: api.ReasonBusy, Message: "the host is stopping"}
	}
	if !r.running.CompareAndSwap(false, true) {
		return &api.Error{Reason: api.ReasonRestarting, Message: "the host is already restarting"}
	}
	exe, checked, err := r.check(ctx)
	if err != nil {
		r.running.Store(false)
		return err
	}
	go r.run(exe, checked)
	return nil
}

// check finds the binary on disk, reads its build ID and runs its
// preflight, returning the binary and the build ID it checked.
func (r *hostRestart) check(ctx context.Context) (exe, checked string, err error) {
	exe, err = r.executable()
	if err != nil {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: "can't reload: " + err.Error()}
	}
	checked, err = r.buildID(exe)
	if err != nil {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: "can't reload: " + err.Error()}
	}
	if _, err := r.preflight(ctx, exe, r.workDir, r.dataDir); err != nil {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: "new binary failed its check: " + err.Error()}
	}
	if err := r.canHost(ctx, exe); err != nil {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: err.Error()}
	}
	return exe, checked, nil
}

func (r *hostRestart) run(exe, checked string) {
	r.setState(api.HostRestarting)
	if err := r.drain(r.ctx); err != nil {
		slog.Warn("The restart's drain didn't carry everything", "error", err)
	}
	var failed error
	if now, err := r.buildID(exe); err != nil || now != checked {
		var rechecked string
		if _, rechecked, failed = r.check(r.ctx); failed == nil {
			checked = rechecked
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopped:
		r.running.Store(false)
	case failed != nil:
		slog.Error("The binary changed during the restart and fails its check; resuming in place", "error", failed)
		if err := r.resume(r.ctx); err != nil {
			slog.Error("Failed to resume after an abandoned restart", "error", err)
		}
		r.setState(api.HostReady)
		r.running.Store(false)
	default:
		r.ready <- restartTarget{exe: exe, buildID: checked}
	}
}

// idle reports whether no restart is under way.
func (r *hostRestart) idle() bool {
	return !r.running.Load()
}

// restartTarget is the binary a restart execs and the build ID its
// preflight checked.
type restartTarget struct {
	exe, buildID string
}

// hostExec replaces a drained host with its new binary (upgrade design
// point 8): the new process carries on as instanceID, holding the host
// lock this one passes, so no other host can start in between.
type hostExec struct {
	// buildID reads the target's build ID now, which must still be the one
	// checked.
	buildID    func(path string) (string, error)
	instanceID string
	args       []string
	// keep leaves this instance registered for the new process.
	keep func()
	// closeServe stops serving, leaving the endpoint file restarting.
	closeServe func() error
	shutdown   func()
	// pass readies the host lock to survive the exec.
	pass func() (uintptr, error)
	exec func(exe string, args, env []string) error
}

// run shuts the host down and execs exe. The lock is passed last, after
// shutdown, so no child started during teardown inherits it. It returns
// only when the exec fails, which ends the host.
func (h hostExec) run(target restartTarget) error {
	exe := target.exe
	h.keep()
	if err := h.closeServe(); err != nil {
		slog.Warn("Failed to stop serving cleanly for the restart", "error", err)
	}
	h.shutdown()
	fd, err := h.pass()
	if err != nil {
		return err
	}
	// Shutdown takes seconds, so an install can land meanwhile. Exiting
	// instead leaves the drained turns to the next host of this directory.
	if now, err := h.buildID(exe); err != nil || now != target.buildID {
		return fmt.Errorf("the binary %s changed after its check, so the host won't exec it; the next host for this directory resumes its turns", exe)
	}
	env := append(reload.StartupEnv(), reload.PassEnv(reload.Passed{InstanceID: h.instanceID, LockFD: int(fd)})...)
	if err := h.exec(exe, h.args, env); err != nil {
		return fmt.Errorf("exec %s for the restart: %w", exe, err)
	}
	return nil
}

// stop keeps the host from restarting, because it is stopping: a restart
// draining now neither execs nor resumes, leaving its drain to the stop,
// and no new one starts.
func (r *hostRestart) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
}
