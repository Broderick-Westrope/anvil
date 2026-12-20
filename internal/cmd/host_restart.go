package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/version"
)

type hostRestart struct {
	ctx              context.Context
	workDir, dataDir string
	key              string
	instanceID       string
	executable       func() (string, error)
	buildID          func(path string) (string, error)
	preflight        func(ctx context.Context, exe, workDir, dataDir string) (string, error)
	canHost          func(ctx context.Context, exe string) error
	schema           func(ctx context.Context) error
	drain            func(ctx context.Context) error
	resume           func(ctx context.Context) error
	setState         func(api.HostState)
	ready            chan restartTarget
	running          atomic.Bool
	mu               sync.Mutex
	stopped          bool
}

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

func (r *hostRestart) check(ctx context.Context) (exe, checked string, err error) {
	if r.instanceID == "" {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: "can't reload: this host's jobs aren't persisted, so a restart would lose them"}
	}
	exe, err = r.executable()
	if err != nil {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: "can't reload: " + err.Error()}
	}
	if resolved := hosts.ResolveExecutable(exe); r.key != hosts.ChiefKey && hosts.Key(resolved, r.dataDir, r.workDir) != r.key {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: fmt.Sprintf("can't reload: %s now resolves to %s, whose host would be another one; quit and start it fresh", exe, resolved)}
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
	if err := r.schema(ctx); err != nil {
		return "", "", &api.Error{Reason: api.ReasonPreflightFailed, Message: "can't reload: the database can't keep this host's turns: " + err.Error()}
	}
	return exe, checked, nil
}

func (r *hostRestart) run(exe, checked string) {
	r.setState(api.HostRestarting)
	failed := r.drain(r.ctx)
	if now, err := r.buildID(exe); failed == nil && (err != nil || now != checked) {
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
		slog.Error("The restart can't go ahead; resuming in place", "error", failed)
		if err := r.resume(r.ctx); err != nil {
			slog.Error("Failed to resume after an abandoned restart", "error", err)
		}
		r.setState(api.HostReady)
		r.running.Store(false)
	default:
		r.ready <- restartTarget{exe: exe, buildID: checked}
	}
}

func (r *hostRestart) idle() bool {
	return !r.running.Load()
}

type restartTarget struct {
	exe, buildID string
}

type hostExec struct {
	buildID    func(path string) (string, error)
	instanceID string
	args       []string
	keep       func()
	closeServe func() error
	shutdown   func()
	pass       func() (uintptr, error)
	exec       func(exe string, args, env []string) error
}

func (h hostExec) run(target restartTarget) error {
	exe := target.exe
	h.keep()
	if err := h.closeServe(); err != nil {
		slog.Warn("Failed to stop serving cleanly for the restart", "error", err)
	}
	h.shutdown()
	if now, err := h.buildID(exe); err != nil || now != target.buildID {
		return fmt.Errorf("the binary %s changed after its check, so the host won't exec it; the next host for this directory resumes its turns", exe)
	}
	// Last before exec, so nothing spawned meanwhile inherits the lock.
	fd, err := h.pass()
	if err != nil {
		return err
	}
	env := append(reload.StartupEnv(), reload.PassEnv(reload.Passed{InstanceID: h.instanceID, LockFD: int(fd)})...)
	if err := h.exec(exe, h.args, env); err != nil {
		return fmt.Errorf("exec %s for the restart: %w", exe, err)
	}
	return nil
}

func (r *hostRestart) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
}

func hostUpdateWatch(exe, running string, restart *hostRestart, busy func() bool, ready func(string), failed func(buildID, reason string), lastInput func() time.Time) hosts.UpdateWatch {
	return hosts.UpdateWatch{
		Running:   running,
		Hash:      version.NewFileWatch(exe).BuildID,
		Busy:      func() bool { return !restart.idle() || busy() },
		LastInput: lastInput,
		Restart:   restart.start,
		Ready:     ready,
		Failed:    failed,
	}
}
