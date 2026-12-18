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

type hostRestart struct {
	ctx              context.Context
	workDir, dataDir string
	executable       func() (string, error)
	buildID          func(path string) (string, error)
	preflight        func(ctx context.Context, exe, workDir, dataDir string) (string, error)
	canHost          func(ctx context.Context, exe string) error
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
	fd, err := h.pass()
	if err != nil {
		return err
	}
	if now, err := h.buildID(exe); err != nil || now != target.buildID {
		return fmt.Errorf("the binary %s changed after its check, so the host won't exec it; the next host for this directory resumes its turns", exe)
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
