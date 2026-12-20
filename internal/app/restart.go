package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

const restartKillWait = 5 * time.Second

// Drain readies the app for a restart: once the coordinator stops
// admitting work it kills every shell job, each job's session hearing it
// ended for the restart, and holds foreground shells from becoming jobs
// until ResumeAfterRestart, then waits for turns to stop as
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

// RepairSchema adds what the database lacks of this build's schema, or
// says why it can't, so a restart refuses before its drain stops a turn
// whose resume marker couldn't then be written.
func (app *App) RepairSchema(ctx context.Context) error {
	if app.conn == nil {
		return nil
	}
	return db.RepairSchema(ctx, app.conn)
}

func (app *App) ResumeAfterRestart(ctx context.Context) error {
	return app.resumeAfterRestart(ctx, shell.GetBackgroundShellManager())
}

func (app *App) resumeAfterRestart(ctx context.Context, mgr *shell.BackgroundShellManager) error {
	mgr.EndRestart()
	if app.AgentCoordinator == nil {
		return nil
	}
	return app.AgentCoordinator.ResumeAfterRestart(ctx)
}

func (app *App) AbandonRestart(ctx context.Context, why string) error {
	if app.AgentCoordinator == nil {
		return nil
	}
	return app.AgentCoordinator.AbandonRestart(ctx, why)
}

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

func (app *App) ResumeStranded(ctx context.Context, dir string) error {
	if app.AgentCoordinator == nil {
		return nil
	}
	return app.AgentCoordinator.ResumeStranded(ctx, dir)
}

func (app *App) resumeStrandedOnOpen(sessionID string) {
	if app.AgentCoordinator == nil {
		return
	}
	if _, opened := app.strandedOpened.LoadOrStore(sessionID, struct{}{}); opened {
		return
	}
	go func() {
		if err := app.AgentCoordinator.ResumeStrandedSession(app.globalCtx, sessionID); err != nil {
			slog.Warn("Failed to recover work a dead Anvil process left in the session", "session", sessionID, "error", err)
		}
	}()
}
