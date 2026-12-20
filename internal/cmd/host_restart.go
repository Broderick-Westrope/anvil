package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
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
	_, err := r.begin(ctx)
	return err
}

func (r *hostRestart) startAndWait(ctx context.Context) error {
	outcome, err := r.begin(ctx)
	if err != nil {
		return err
	}
	select {
	case err := <-outcome:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

var (
	errHostStopping      = &api.Error{Reason: api.ReasonBusy, Message: "the host is stopping"}
	errStoppedMidRestart = fmt.Errorf("the host stopped during its restart: %w", context.Canceled)
)

func (r *hostRestart) begin(ctx context.Context) (<-chan error, error) {
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return nil, errHostStopping
	}
	if !r.running.CompareAndSwap(false, true) {
		return nil, &api.Error{Reason: api.ReasonRestarting, Message: "the host is already restarting"}
	}
	exe, checked, err := r.check(ctx)
	if err != nil {
		r.running.Store(false)
		return nil, err
	}
	outcome := make(chan error, 1)
	go func() { outcome <- r.run(exe, checked) }()
	return outcome, nil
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

func (r *hostRestart) run(exe, checked string) error {
	r.setState(api.HostRestarting)
	failed := r.drain(r.ctx)
	if failed != nil {
		failed = fmt.Errorf("the restart's drain failed: %w", failed)
	}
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
		return errStoppedMidRestart
	case failed != nil:
		slog.Error("The restart can't go ahead; resuming in place", "error", failed)
		if err := r.resume(r.ctx); err != nil {
			slog.Error("Failed to resume after an abandoned restart", "error", err)
		}
		r.setState(api.HostReady)
		r.running.Store(false)
		return failed
	default:
		r.ready <- restartTarget{exe: exe, buildID: checked}
		return nil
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
	models     map[config.SelectedModelType]config.SelectedModel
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
	env := append(reload.StartupEnv(), reload.PassEnv(reload.Passed{InstanceID: h.instanceID, LockFD: int(fd), Models: h.models})...)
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

type hostUpdateDeps struct {
	busy      func() bool
	shells    func() bool
	lastInput func() time.Time
	ready     func(buildID string, restartAt time.Time)
	failed    func(buildID, reason string)
}

func hostUpdateWatch(exe, running string, restart *hostRestart, deps hostUpdateDeps) hosts.UpdateWatch {
	return hosts.UpdateWatch{
		Running:   running,
		Hash:      version.NewFileWatch(exe).BuildID,
		Busy:      deps.busy,
		Blocked:   func() bool { return !restart.idle() || deps.shells() },
		LastInput: deps.lastInput,
		Restart:   restart.startAndWait,
		Ready:     deps.ready,
		Failed:    deps.failed,
	}
}
