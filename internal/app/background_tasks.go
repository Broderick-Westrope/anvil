package app

import (
	"context"
	"os"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/restart"
)

// backgroundInterruptWait bounds how long quitting waits for background
// task calls to record themselves interrupted; any still running after it
// are left for restart recovery.
const backgroundInterruptWait = 3 * time.Second

// coordinatorOptions configures the coordinator beyond its required
// dependencies. Background task calls, runner claims and what a restart
// carries need job persistence, whose instance ID lets a restart find the
// calls, markers and prompts this process leaves and other processes
// judge its claims.
func (app *App) coordinatorOptions() []agent.CoordinatorOption {
	// Job wake is enabled exactly when the interactive TUI runs, which is
	// also when someone can see a network wait and stop it.
	opts := []agent.CoordinatorOption{
		agent.WithSecrets(app.secrets), agent.WithNetworkWait(app.jobWaker.enabled.Load), agent.WithHerdrTab(app.HerdrTab),
	}
	if app.config != nil && app.config.Overrides().DirCheck != nil {
		opts = append(opts, agent.WithDirCheck(app.config.Overrides().DirCheck))
	}
	if app.jobs != nil {
		self := jobstore.Runner{InstanceID: app.jobs.store.InstanceID(), PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
		opts = append(opts,
			agent.WithBackgroundTasks(app.jobs.store.InstanceID(), app.jobWaker.enabled.Load),
			agent.WithRunnerClaims(jobstore.NewSessionRunners(app.jobs.q, self)),
			agent.WithRestarts(restart.NewStore(app.jobs.q), self),
		)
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
