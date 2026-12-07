package app

import (
	"context"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
)

// backgroundInterruptWait bounds how long quitting waits for background
// task calls to record themselves interrupted; any still running after it
// are left for restart recovery.
const backgroundInterruptWait = 3 * time.Second

// coordinatorOptions configures the coordinator beyond its required
// dependencies. Background task calls need job persistence, whose
// instance ID lets a restart find the calls this process leaves running.
func (app *App) coordinatorOptions() []agent.CoordinatorOption {
	// Job wake is enabled exactly when the interactive TUI runs, which is
	// also when someone can see a network wait and stop it.
	opts := []agent.CoordinatorOption{agent.WithSecrets(app.secrets), agent.WithNetworkWait(app.jobWaker.enabled.Load)}
	if app.jobs != nil {
		opts = append(opts, agent.WithBackgroundTasks(app.jobs.store.InstanceID(), app.jobWaker.enabled.Load))
	}
	return opts
}

// adoptBackgroundCalls takes over dead processes' background task calls
// through the current coordinator, which onboarding can replace.
func (app *App) adoptBackgroundCalls(ctx context.Context) {
	if coord := app.AgentCoordinator; coord != nil {
		coord.AdoptBackgroundCalls(ctx)
	}
}
