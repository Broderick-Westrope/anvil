package agent

import (
	"encoding/json"
	"fmt"
	"testing"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

// cacheMarked is any part of a Messages API request that can carry a
// cache marker.
type cacheMarked struct {
	CacheControl map[string]any `json:"cache_control"`
}

// cacheMarkedRequest holds the parts of a Messages API request where
// Anvil places cache markers: the system prompt, the last tool and the
// last messages.
type cacheMarkedRequest struct {
	Model    string        `json:"model"`
	System   []cacheMarked `json:"system"`
	Tools    []cacheMarked `json:"tools"`
	Messages []struct {
		Content []cacheMarked `json:"content"`
	} `json:"messages"`
}

// markers returns every cache marker in r.
func (r cacheMarkedRequest) markers() []map[string]any {
	parts := append(append([]cacheMarked(nil), r.System...), r.Tools...)
	for _, msg := range r.Messages {
		parts = append(parts, msg.Content...)
	}
	var out []map[string]any
	for _, part := range parts {
		if part.CacheControl != nil {
			out = append(out, part.CacheControl)
		}
	}
	return out
}

// cacheWritingUsage returns a usage func for newRecordingAnthropicServerFor
// that reports cacheWrite tokens written to the cache, all at the TTL the
// request's markers asked for, as Anthropic does when every marker in a
// request has the same TTL.
func cacheWritingUsage(t *testing.T, cacheWrite int) func(body []byte) string {
	t.Helper()
	return func(body []byte) string {
		var req cacheMarkedRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		written5m := cacheWrite
		written1h := 0
		if markers := req.markers(); len(markers) > 0 && markers[0]["ttl"] == "1h" {
			written5m = 0
			written1h = cacheWrite
		}
		return fmt.Sprintf(`{"input_tokens":10,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d},"output_tokens":0}`,
			cacheWrite, written5m, written1h)
	}
}

// TestTheChiefKeepsItsCacheForAnHour runs one turn through a real
// coordinator and checks the cache markers the turn sends, the price its
// cache writes are charged at, and what step_usage records. The chief sits
// idle between leads' reports for longer than the default five minutes,
// so its turns on the anthropic provider ask for an hour, and those writes
// cost twice the input price rather than catwalk's five-minute write
// price. Other sessions and providers keep the five-minute default.
func TestTheChiefKeepsItsCacheForAnHour(t *testing.T) {
	t.Parallel()
	const (
		largeModel   = "claude-cache-large"
		smallModel   = "claude-cache-small"
		cacheWrite   = 100_000
		priceInput   = 4.0
		price5mWrite = 5.0
	)
	fiveMinuteMarker := map[string]any{"type": "ephemeral"}
	fiveMinuteCost := (cacheWrite*price5mWrite + 10*priceInput) / 1e6
	fiveMinuteSplit := map[string]int64{"cache_write_5m_tokens": cacheWrite, "cache_write_1h_tokens": 0}
	tests := map[string]struct {
		providerID string
		// chiefProcess runs the coordinator as the chief, with target
		// "chief" (its session) or "lead" (a child of it).
		chiefProcess    bool
		target          string
		wantMarker      map[string]any
		wantPolicy      string
		wantSplit       map[string]int64
		wantWritePrice  float64
		wantSessionCost float64
	}{
		"ordinary session": {
			providerID:      "anthropic",
			target:          "chief",
			wantMarker:      fiveMinuteMarker,
			wantPolicy:      cachePolicyAnthropicEphemeral,
			wantSplit:       fiveMinuteSplit,
			wantWritePrice:  price5mWrite,
			wantSessionCost: fiveMinuteCost,
		},
		"chief": {
			providerID:   "anthropic",
			chiefProcess: true,
			target:       "chief",
			wantMarker:   map[string]any{"type": "ephemeral", "ttl": "1h"},
			wantPolicy:   cachePolicyAnthropicEphemeral1h,
			wantSplit:    map[string]int64{"cache_write_5m_tokens": 0, "cache_write_1h_tokens": cacheWrite},
			// Anthropic bills 1-hour writes at twice the input price.
			wantWritePrice:  2 * priceInput,
			wantSessionCost: (cacheWrite*2*priceInput + 10*priceInput) / 1e6,
		},
		"a child session run through the chief's agent": {
			providerID:      "anthropic",
			chiefProcess:    true,
			target:          "lead",
			wantMarker:      fiveMinuteMarker,
			wantPolicy:      cachePolicyAnthropicEphemeral,
			wantSplit:       fiveMinuteSplit,
			wantWritePrice:  price5mWrite,
			wantSessionCost: fiveMinuteCost,
		},
		// Other provider IDs on the Anthropic API, such as MiniMax or a
		// custom one, may not honour the TTL or bill it at this rate.
		"chief on another Anthropic-type provider": {
			providerID:      "other-anthropic",
			chiefProcess:    true,
			target:          "chief",
			wantMarker:      fiveMinuteMarker,
			wantPolicy:      cachePolicyAnthropicEphemeral,
			wantSplit:       fiveMinuteSplit,
			wantWritePrice:  price5mWrite,
			wantSessionCost: fiveMinuteCost,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			server := newRecordingAnthropicServerFor(t, largeModel, cacheWritingUsage(t, cacheWrite))

			cfg, err := config.Init(env.workingDir, "", false)
			require.NoError(t, err)
			cfg.Config().Providers.Set(tt.providerID, config.ProviderConfig{
				ID: tt.providerID, Type: catwalk.TypeAnthropic, APIKey: "dummy-api-key", BaseURL: server.URL,
				Models: []catwalk.Model{
					{ID: largeModel, ContextWindow: 200000, DefaultMaxTokens: 1024, CostPer1MIn: priceInput, CostPer1MInCached: price5mWrite},
					{ID: smallModel, ContextWindow: 200000, DefaultMaxTokens: 1024},
				},
			})
			cfg.Config().Models = map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {Provider: tt.providerID, Model: largeModel},
				config.SelectedModelTypeSmall: {Provider: tt.providerID, Model: smallModel},
			}

			create := env.sessions.Create
			if tt.chiefProcess {
				create = env.sessions.CreateChiefSession
			}
			chief, err := create(t.Context(), "Chief", env.workingDir)
			require.NoError(t, err)
			if tt.chiefProcess {
				cfg.Overrides().ChiefSessionID = chief.ID
			}
			target := chief.ID
			if tt.target == "lead" {
				target = newTestChild(t, env, chief.ID)
			}

			coord, err := NewCoordinator(t.Context(), cfg, env.sessions, env.messages, env.permissions,
				*env.filetracker, nil, nil, nil, nil, nil, nil, env.usage)
			require.NoError(t, err)
			t.Cleanup(coord.(*coordinator).WaitBackgroundJobs)
			_, err = coord.Run(t.Context(), target, "hello")
			require.NoError(t, err)

			var markers []map[string]any
			for _, body := range server.recorded() {
				var req cacheMarkedRequest
				require.NoError(t, json.Unmarshal(body, &req))
				markers = append(markers, req.markers()...)
			}
			// The system prompt, the last tool and the user message.
			require.GreaterOrEqual(t, len(markers), 3)
			for _, marker := range markers {
				require.Equal(t, tt.wantMarker, marker)
			}

			got, err := env.sessions.Get(t.Context(), target)
			require.NoError(t, err)
			require.InDelta(t, tt.wantSessionCost, got.Cost, 1e-9)

			require.NoError(t, env.usage.Close(t.Context()))
			var writePrice float64
			var policy, raw string
			require.NoError(t, env.conn.QueryRowContext(t.Context(),
				`SELECT price_cache_write, cache_policy, raw_usage FROM step_usage WHERE kind = 'turn' AND model = ?`, largeModel).Scan(&writePrice, &policy, &raw))
			require.Equal(t, tt.wantWritePrice, writePrice)
			require.Equal(t, tt.wantPolicy, policy)
			var recorded struct {
				Extra map[string]int64 `json:"extra"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &recorded))
			require.Equal(t, tt.wantSplit, recorded.Extra)
		})
	}
}

// TestCacheTTLNeedsTheAnthropicProviderAndATopLevelSession checks the
// gate on its own, since the coordinator test can only reach a provider
// whose ID and type agree.
func TestCacheTTLNeedsTheAnthropicProviderAndATopLevelSession(t *testing.T) {
	t.Parallel()
	anthropicModel := func(id, providerType string) Model {
		return Model{
			Model:    providerModel{provider: providerType, model: "claude"},
			ModelCfg: config.SelectedModel{Provider: id},
		}
	}
	tests := map[string]struct {
		longCache bool
		model     Model
		parent    string
		want      string
	}{
		"top-level session on anthropic":         {longCache: true, model: anthropicModel("anthropic", "anthropic"), want: longCacheTTL},
		"agent without LongCache":                {model: anthropicModel("anthropic", "anthropic")},
		"child session":                          {longCache: true, model: anthropicModel("anthropic", "anthropic"), parent: "chief"},
		"other provider ID on the Anthropic API": {longCache: true, model: anthropicModel("minimax", "anthropic")},
		"anthropic ID on another provider type":  {longCache: true, model: anthropicModel("anthropic", "openai-compat")},
		"bedrock":                                {longCache: true, model: anthropicModel("bedrock", "bedrock")},
		"no model":                               {longCache: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := &sessionAgent{longCache: tc.longCache}
			require.Equal(t, tc.want, a.cacheTTL(tc.model, tc.parent))
		})
	}
}

func TestOnlyTheChiefsAgentKeepsItsCacheForAnHour(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env, asChief)

	tests := map[string]struct {
		agentName string
		depth     int
		want      bool
	}{
		"the chief":       {agentName: config.AgentOrchestrator, depth: chiefDepth, want: true},
		"a lead":          {agentName: config.AgentLead, depth: chiefDepth - 1, want: false},
		"a specialist":    {agentName: "helper", depth: chiefDepth - 2, want: false},
		"an orchestrator": {agentName: config.AgentOrchestrator, depth: chiefDepth - 1, want: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agent, err := c.getOrBuildAgent(t.Context(), tt.agentName, tt.depth, "")
			require.NoError(t, err)
			require.Equal(t, tt.want, agent.(*sessionAgent).longCache)
		})
	}
}

func TestPricedForCacheTTL(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		ttl       string
		input     float64
		write     float64
		wantWrite float64
	}{
		"an hour doubles the input price":                         {ttl: longCacheTTL, input: 3, write: 3.75, wantWrite: 6},
		"the default keeps catwalk's write price":                 {ttl: "", input: 3, write: 3.75, wantWrite: 3.75},
		"an hour with no input price keeps catwalk's write price": {ttl: longCacheTTL, input: 0, write: 3.75, wantWrite: 3.75},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			model := Model{CatwalkCfg: catwalk.Model{CostPer1MIn: tt.input, CostPer1MInCached: tt.write}}
			require.Equal(t, tt.wantWrite, pricedForCacheTTL(model, tt.ttl).CatwalkCfg.CostPer1MInCached)
		})
	}
}
