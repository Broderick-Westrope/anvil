package remote

import "github.com/Broderick-Westrope/anvil/internal/config"

// Config and Resolver read this host's config store; the contract's config
// projection replaces them.
func (w *Workspace) Config() *config.Config            { return w.store.Config() }
func (w *Workspace) Resolver() config.VariableResolver { return w.store.Resolver() }
