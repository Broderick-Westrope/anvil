package app

import (
	"context"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

// restartKillWait bounds how long a restart waits for killed shell jobs
// to exit.
const restartKillWait = 5 * time.Second

// Drain readies the app for a restart: once the coordinator stops
// admitting work it kills every shell job, each job's session hearing it
// ended for the restart, then waits for turns to stop as
// agent.Coordinator.Drain does.
func (app *App) Drain(ctx context.Context, deadline time.Duration, opts agent.DrainOptions) error {
	return app.drain(ctx, shell.GetBackgroundShellManager(), deadline, opts)
}

func (app *App) drain(ctx context.Context, mgr *shell.BackgroundShellManager, deadline time.Duration, opts agent.DrainOptions) error {
	if app.AgentCoordinator == nil {
		return nil
	}
	opts.AtStart = func() {
		killCtx, cancel := context.WithTimeout(ctx, restartKillWait)
		defer cancel()
		mgr.KillForRestart(killCtx)
	}
	return app.AgentCoordinator.Drain(ctx, deadline, opts)
}

// RestartJobs lists the running shell jobs a restart would kill.
func (app *App) RestartJobs() []shell.JobInfo {
	return restartJobs(shell.GetBackgroundShellManager())
}

func restartJobs(mgr *shell.BackgroundShellManager) []shell.JobInfo {
	var running []shell.JobInfo
	for _, info := range mgr.ListAll() {
		if !info.Done {
			running = append(running, info)
		}
	}
	return running
}

// ResumeAfterRestart resumes the turns this instance's drain stopped and
// restores what it carried (agent.Coordinator.ResumeAfterRestart).
func (app *App) ResumeAfterRestart(ctx context.Context) error {
	if app.AgentCoordinator == nil {
		return nil
	}
	return app.AgentCoordinator.ResumeAfterRestart(ctx)
}

// AbandonRestart drops what this instance's drain left for a restart, with
// a notice to each session (agent.Coordinator.AbandonRestart).
func (app *App) AbandonRestart(ctx context.Context, why string) error {
	if app.AgentCoordinator == nil {
		return nil
	}
	return app.AgentCoordinator.AbandonRestart(ctx, why)
}

// KeepInstance makes Shutdown leave this instance registered, for the
// process a restart execs, which carries on as it.
func (app *App) KeepInstance() {
	if app.jobs != nil {
		app.jobs.keepInstance()
	}
}

// InstanceID is the ID this process is registered under, which a restart
// passes to the process it execs; "" when jobs aren't persisted.
func (app *App) InstanceID() string {
	if app.jobs == nil {
		return ""
	}
	return app.jobs.store.InstanceID()
}

// ResumeStranded resumes what dead instances left for this process, a
// host in dir (agent.Coordinator.ResumeStranded).
func (app *App) ResumeStranded(ctx context.Context, dir string) error {
	if app.AgentCoordinator == nil {
		return nil
	}
	return app.AgentCoordinator.ResumeStranded(ctx, dir)
}
