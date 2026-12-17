package apiserver

import (
	"context"
	"encoding/json"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// configMethods carries the config projection, config writes and the
// skill and command catalogues.
func (s *Server) configMethods() map[string]method {
	read := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, agentAllowed: true}
	}
	return map[string]method{
		"config.get": read(handle(s.configGet)),

		"provider.has_key": {fn: handle(s.providerHasKey)},
	}
}

type providerRef struct {
	Provider string `json:"provider"`
}

func (s *Server) configGet(context.Context, *callContext, empty) (api.Config, error) {
	return s.configProjection(), nil
}

// providerHasKey resolves the provider's api_key on the server, which may
// expand a template such as $OPENAI_API_KEY. The key itself never leaves.
func (s *Server) providerHasKey(_ context.Context, _ *callContext, p providerRef) (api.ProviderHasKey, error) {
	pc, ok := s.ws.Config().Providers.Get(p.Provider)
	return api.ProviderHasKey{HasKey: ok && pc.HasAPIKey(s.ws.Resolver())}, nil
}

// configProjection is the config as clients see it, for config.get, the
// config.changed event and the project snapshot.
func (s *Server) configProjection() api.Config {
	var triage int64
	if t := s.ws.PermissionLastTriage(); !t.IsZero() {
		triage = t.UnixMilli()
	}
	var docker *bool
	if available, known := config.DockerMCPAvailabilityCached(); known {
		docker = &available
	}
	return apiconv.Config(s.ws.Config(), triage, docker)
}
