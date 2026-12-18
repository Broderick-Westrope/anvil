package app

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

type keptJobs struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (app *App) KeepJobs(ids []string) {
	app.kept.mu.Lock()
	defer app.kept.mu.Unlock()
	if app.kept.ids == nil {
		app.kept.ids = make(map[string]bool)
	}
	for _, id := range ids {
		app.kept.ids[id] = true
	}
}

func (app *App) keptJobRunning(mgr *shell.BackgroundShellManager) bool {
	app.kept.mu.Lock()
	defer app.kept.mu.Unlock()
	for _, info := range mgr.ListAll() {
		if !info.Done && app.kept.ids[info.ID] {
			return true
		}
	}
	return false
}

// HasWork reports whether a host has work that keeps it up with no client
// attached: a running turn or runner claim, a background call it runs, a
// shell job kept at quit, a pending prompt, a notice it would wake a
// session for, or, in the chief host, an open lead or question.
func (app *App) HasWork(ctx context.Context) bool {
	return app.hasWork(ctx, shell.GetBackgroundShellManager())
}

func (app *App) hasWork(ctx context.Context, mgr *shell.BackgroundShellManager) bool {
	if app.agentWorking() || app.keptJobRunning(mgr) {
		return true
	}
	w := app.waker()
	if w.hasWakingWork(ctx) {
		return true
	}
	if chief := w.chief(); chief != "" {
		return app.chiefHasOpenLeads(ctx, chief)
	}
	return false
}

func (app *App) chiefHasOpenLeads(ctx context.Context, chief string) bool {
	leads, err := app.Sessions.ChiefLeads(ctx, chief, false)
	if err != nil {
		slog.Warn("Failed to read the chief's open leads; keeping the host up", "error", err)
		return true
	}
	if len(leads) > 0 {
		return true
	}
	questions, err := app.Sessions.ListOpenQuestions(ctx, chief)
	if err != nil {
		slog.Warn("Failed to read the chief's open questions; keeping the host up", "error", err)
		return true
	}
	return len(questions) > 0
}

func (app *App) BusyForRestart() bool {
	return app.busyForRestart(shell.GetBackgroundShellManager())
}

func (app *App) busyForRestart(mgr *shell.BackgroundShellManager) bool {
	if app.agentWorking() {
		return true
	}
	return slices.ContainsFunc(mgr.ListAll(), func(info shell.JobInfo) bool { return !info.Done })
}

func (app *App) agentWorking() bool {
	if c := app.AgentCoordinator; c != nil {
		if c.IsBusy() || len(c.RunningBackgroundTasks("")) > 0 {
			return true
		}
		if o, ok := c.(agent.ClaimObservable); ok && len(o.ClaimedSessions()) > 0 {
			return true
		}
	}
	if app.Permissions != nil {
		if _, ok := app.Permissions.PendingRequest(); ok {
			return true
		}
	}
	return false
}
