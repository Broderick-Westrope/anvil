package app

import (
	"slices"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/agent"
)

// coordinatorHooks are called with every coordinator the app builds, so
// something that taps the coordinator's events survives a rebuild.
type coordinatorHooks struct {
	mu    sync.Mutex
	hooks []func(agent.Coordinator)
}

// OnCoordinator calls fn with the current coordinator, if there is one,
// and again with every coordinator InitOrchestratorAgent builds later.
func (app *App) OnCoordinator(fn func(agent.Coordinator)) {
	app.coordHooks.mu.Lock()
	app.coordHooks.hooks = append(app.coordHooks.hooks, fn)
	current := app.AgentCoordinator
	app.coordHooks.mu.Unlock()
	if current != nil {
		fn(current)
	}
}

func (app *App) callCoordinatorHooks(c agent.Coordinator) {
	app.coordHooks.mu.Lock()
	hooks := slices.Clone(app.coordHooks.hooks)
	app.coordHooks.mu.Unlock()
	for _, fn := range hooks {
		fn(c)
	}
}
