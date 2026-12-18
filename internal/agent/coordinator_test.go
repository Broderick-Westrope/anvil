package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/bedrock"
	"charm.land/fantasy/providers/openaicompat"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/agent/prompt"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/discover"
	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/plugin"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/stretchr/testify/assert" //nolint:depguard // Reports failures off the test goroutine, where require would stop the wrong goroutine.
	"github.com/stretchr/testify/require"
)

// mockSessionAgent is a minimal mock for the SessionAgent interface.
type mockSessionAgent struct {
	model     Model
	runFunc   func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error)
	setModels func() // Optional; runs on every SetModels call.
	// wakeFunc, when set, handles RunWake.
	wakeFunc  func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error)
	overhead  int
	cancelled []string
}

func (m *mockSessionAgent) Run(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
	return m.runFunc(ctx, call)
}

func (m *mockSessionAgent) Model() Model         { return m.model }
func (m *mockSessionAgent) RequestOverhead() int { return m.overhead }
func (m *mockSessionAgent) SetModels(large, small Model) {
	if m.setModels != nil {
		m.setModels()
	}
}
func (m *mockSessionAgent) SetProviderConfig(_ config.ProviderConfig) {}
func (m *mockSessionAgent) SetTools(tools []fantasy.AgentTool)        {}
func (m *mockSessionAgent) SetMCPListing(mcpListing)                  {}
func (m *mockSessionAgent) SetSystemPrompt(systemPrompt string)       {}
func (m *mockSessionAgent) Cancel(sessionID string) {
	m.cancelled = append(m.cancelled, sessionID)
}
func (m *mockSessionAgent) CancelAll()                          {}
func (m *mockSessionAgent) IsSessionBusy(sessionID string) bool { return false }
func (m *mockSessionAgent) IsBusy() bool                        { return false }
func (m *mockSessionAgent) Summarize(context.Context, string, fantasy.ProviderOptions) error {
	return nil
}

func (m *mockSessionAgent) WakeAllowed(string, jobevents.Deliverable) bool { return true }

func (m *mockSessionAgent) RunWake(ctx context.Context, call SessionAgentCall, _ func() bool) (*fantasy.AgentResult, error) {
	if m.wakeFunc != nil {
		return m.wakeFunc(ctx, call)
	}
	return nil, nil
}
func (m *mockSessionAgent) IsSummarizing(string) bool { return false }

// newTestCoordinator creates a minimal coordinator for unit testing runSubAgent.
func newTestCoordinator(t *testing.T, env fakeEnv, providerID string, providerCfg config.ProviderConfig) *coordinator {
	cfg, err := config.Init(env.workingDir, "", false)
	require.NoError(t, err)
	cfg.Config().Providers.Set(providerID, providerCfg)
	return &coordinator{
		cfg:         cfg,
		sessions:    env.sessions,
		messages:    env.messages,
		permissions: env.permissions,
	}
}

// newMockAgent creates a mockSessionAgent with the given provider and run function.
func newMockAgent(providerID string, maxTokens int64, runFunc func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error)) *mockSessionAgent {
	return &mockSessionAgent{
		model: Model{
			CatwalkCfg: catwalk.Model{
				DefaultMaxTokens: maxTokens,
			},
			ModelCfg: config.SelectedModel{
				Provider: providerID,
			},
		},
		runFunc: runFunc,
	}
}

// agentResultWithText creates a minimal AgentResult with the given text response.
func agentResultWithText(text string) *fantasy.AgentResult {
	return &fantasy.AgentResult{
		Response: fantasy.Response{
			Content: fantasy.ResponseContent{
				fantasy.TextContent{Text: text},
			},
		},
	}
}

func TestRunSubAgent(t *testing.T) {
	const providerID = "test-provider"
	providerCfg := config.ProviderConfig{ID: providerID}

	t.Run("happy path", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
			assert.Equal(t, "do something", call.Prompt)
			assert.Equal(t, int64(4096), call.MaxOutputTokens)
			return agentResultWithText("done"), nil
		})

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "do something",
			SessionTitle:   "Test Session",
		})
		require.NoError(t, err)
		assert.Equal(t, "done", resp.Content)
		assert.False(t, resp.IsError)
	})

	t.Run("sampling falls back to catwalk defaults", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		var got SessionAgentCall
		agent := newMockAgent(providerID, 4096, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
			got = call
			return agentResultWithText("done"), nil
		})
		agent.model.CatwalkCfg.Options = catwalk.ModelOptions{
			Temperature:      new(0.3),
			TopP:             new(0.8),
			TopK:             new(int64(40)),
			FrequencyPenalty: new(0.1),
			PresencePenalty:  new(0.2),
		}
		agent.model.ModelCfg.TopP = new(0.9)

		_, err = coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "do something",
			SessionTitle:   "Test Session",
		})
		require.NoError(t, err)
		require.Equal(t, new(0.3), got.Temperature)
		require.Equal(t, new(0.9), got.TopP)
		require.Equal(t, new(int64(40)), got.TopK)
		require.Equal(t, new(0.1), got.FrequencyPenalty)
		require.Equal(t, new(0.2), got.PresencePenalty)
	})

	t.Run("cost update failure preserves output", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		// Unlike upstream, CreateTaskSession requires the parent session to
		// exist, so we can't start from a missing parent. Instead, delete the
		// parent while the sub-agent runs: output is already produced by the
		// time the cost rollup fails to look the parent up.
		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, func(_ context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
			require.NoError(t, env.sessions.Delete(t.Context(), parentSession.ID))
			return agentResultWithText("output before cost failure"), nil
		})

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)
		assert.False(t, resp.IsError)
		assert.Equal(t, "output before cost failure", resp.Content)
	})

	t.Run("response with text returns it", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, func(_ context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
			return agentResultWithText("the answer"), nil
		})

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)
		assert.False(t, resp.IsError)
		assert.Equal(t, "the answer", resp.Content)
	})

	t.Run("nil result returns error response", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, func(_ context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
			return nil, nil
		})

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)
		assert.True(t, resp.IsError)
		assert.Equal(t, "Sub-agent completed but produced no text output.", resp.Content)
	})

	t.Run("empty result returns error response", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, func(_ context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
			return &fantasy.AgentResult{}, nil
		})

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)
		assert.True(t, resp.IsError)
		assert.Equal(t, "Sub-agent completed but produced no text output.", resp.Content)
	})

	t.Run("ModelCfg.MaxTokens overrides default", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := &mockSessionAgent{
			model: Model{
				CatwalkCfg: catwalk.Model{
					DefaultMaxTokens: 4096,
				},
				ModelCfg: config.SelectedModel{
					Provider:  providerID,
					MaxTokens: 8192,
				},
			},
			runFunc: func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
				assert.Equal(t, int64(8192), call.MaxOutputTokens)
				return agentResultWithText("ok"), nil
			},
		}

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)
		assert.Equal(t, "ok", resp.Content)
	})

	t.Run("session creation failure with canceled context", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, nil)

		// Use a canceled context to trigger CreateTaskSession failure.
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err = coord.runSubAgent(ctx, subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.Error(t, err)
	})

	t.Run("provider not configured", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		// Agent references a provider that doesn't exist in config.
		agent := newMockAgent("unknown-provider", 4096, nil)

		_, err = coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "model provider not configured")
	})

	t.Run("agent run error returns error response", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, func(_ context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
			return nil, errors.New("provider request failed")
		})

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		// runSubAgent returns (errorResponse, nil) when agent.Run fails — not a Go error.
		require.NoError(t, err)
		assert.True(t, resp.IsError)
		assert.Equal(t, "Failed to generate response: provider request failed", resp.Content)
	})

	t.Run("agent run error hands off jobs", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		var autoID, explicitID string
		agent := newMockAgent(providerID, 4096, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
			autoID = startTestJob(t, call.SessionID, "sleep 30", shell.OriginAuto)
			explicitID = startTestJob(t, call.SessionID, "sleep 30", shell.OriginExplicit)
			return nil, errors.New("provider request failed")
		})

		resp, err := coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)
		assert.True(t, resp.IsError)
		assert.Contains(t, resp.Content, "Failed to generate response: provider request failed")
		assert.Contains(t, resp.Content, "<background_jobs>")
		requireJobOwner(t, explicitID, parentSession.ID)
		requireJobGone(t, autoID)
	})

	t.Run("cancelled sub-agent hands off jobs", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var autoID, explicitID string
		agent := newMockAgent(providerID, 4096, func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
			autoID = startTestJob(t, call.SessionID, "sleep 30", shell.OriginAuto)
			explicitID = startTestJob(t, call.SessionID, "sleep 30", shell.OriginExplicit)
			go cancel()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Second):
				return nil, errors.New("context was not cancelled")
			}
		})

		resp, err := coord.runSubAgent(ctx, subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)
		assert.True(t, resp.IsError)
		assert.Contains(t, resp.Content, "cancelled by parent or run cancel")
		requireJobOwner(t, explicitID, parentSession.ID)
		requireJobGone(t, autoID)
	})

	t.Run("session setup callback is invoked", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		var setupCalledWith string
		agent := newMockAgent(providerID, 4096, func(_ context.Context, _ SessionAgentCall) (*fantasy.AgentResult, error) {
			return agentResultWithText("ok"), nil
		})

		_, err = coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
			OnSession: func(sessionID string) {
				setupCalledWith = sessionID
			},
		})
		require.NoError(t, err)
		assert.NotEmpty(t, setupCalledWith, "SessionSetup should have been called")
	})

	t.Run("cost propagation to parent session", func(t *testing.T) {
		env := testEnv(t)
		coord := newTestCoordinator(t, env, providerID, providerCfg)

		parentSession, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
		require.NoError(t, err)

		agent := newMockAgent(providerID, 4096, func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
			// Simulate the agent incurring cost by updating the child session.
			if err := env.sessions.AddCost(ctx, call.SessionID, 0.05); err != nil {
				return nil, err
			}
			return agentResultWithText("ok"), nil
		})

		_, err = coord.runSubAgent(t.Context(), subAgentParams{
			Agent:          agent,
			SessionID:      parentSession.ID,
			AgentMessageID: "msg-1",
			ToolCallID:     "call-1",
			Prompt:         "test",
			SessionTitle:   "Test",
		})
		require.NoError(t, err)

		updated, err := env.sessions.Get(t.Context(), parentSession.ID)
		require.NoError(t, err)
		assert.InDelta(t, 0.05, updated.Cost, 1e-9)
	})
}

func TestGetProviderOptionsReasoningEffort(t *testing.T) {
	// Bedrock is Fantasy's Anthropic under a different provider name; options
	// must land under anthropic.Name so the Anthropic language model picks them up.
	tests := []struct {
		name         string
		providerType catwalk.Type
	}{
		{"anthropic honors reasoning_effort", catwalk.Type(anthropic.Name)},
		{"bedrock honors reasoning_effort", catwalk.Type(bedrock.Name)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			model := Model{
				CatwalkCfg: catwalk.Model{
					ID:              "claude-opus-4-7",
					CanReason:       true,
					ReasoningLevels: []string{"max"},
				},
				ModelCfg: config.SelectedModel{
					Provider:        "test",
					ReasoningEffort: "max",
				},
			}
			providerCfg := config.ProviderConfig{ID: "test", Type: tc.providerType}

			opts := getProviderOptions(model, providerCfg)

			raw, ok := opts[anthropic.Name]
			require.True(t, ok, "options should be keyed under anthropic.Name for type %q", tc.providerType)
			parsed, ok := raw.(*anthropic.ProviderOptions)
			require.True(t, ok)
			require.NotNil(t, parsed.Effort)
			assert.Equal(t, anthropic.Effort("max"), *parsed.Effort)
		})
	}
}

func TestAgentIDToName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		id   string
		want string
	}{
		{"single word", "explorer", "Explorer"},
		{"single word 2", "oracle", "Oracle"},
		{"hyphenated", "devils-advocate", "Devils Advocate"},
		{"single word 3", "fixer", "Fixer"},
		{"empty string", "", ""},
		{"leading hyphen", "-leading", "Leading"},
		{"trailing hyphen", "trailing-", "Trailing"},
		{"double hyphen", "a--b", "A B"},
		{"triple hyphen", "---", ""},
		{"single char", "a", "A"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, agentIDToName(tc.id))
		})
	}
}

func TestReloadPluginsPreservesStateOnFailure(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	cfg, err := config.Init(workingDir, "", false)
	require.NoError(t, err)

	pluginDir := filepath.Join(workingDir, "plug")
	skillDir := filepath.Join(pluginDir, "skills", "plugin-skill")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: plugin-skill\ndescription: plugin skill\n---\nUse it.\n"), 0o644))
	agentsDir := filepath.Join(pluginDir, "agents")
	require.NoError(t, os.MkdirAll(agentsDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentsDir, "helper.md"), []byte("---\nrole: helps\n---\nHelp.\n"), 0o644))
	cfg.Config().Plugins = []config.PluginConfig{{Path: pluginDir}}
	agentsBefore := maps.Clone(cfg.Config().Agents)

	oldSkill := &skills.Skill{Name: "old-skill", Description: "old"}
	coord := &coordinator{
		cfg:          cfg,
		allSkills:    []*skills.Skill{oldSkill},
		activeSkills: []*skills.Skill{oldSkill},
		skillStates:  []*skills.SkillState{{Name: "old-skill", State: skills.StateNormal}},
		skillTracker: skills.NewTracker([]*skills.Skill{oldSkill}),
		agentConfigs: map[string]config.Agent{}, // Missing orchestrator forces reload failure after discovery.
		agentMDs:     map[string]prompt.AgentMD{},
		agents:       csync.NewMap[string, SessionAgent](),
	}

	_, err = coord.ReloadPlugins(t.Context())
	require.Error(t, err)
	require.Equal(t, []*skills.Skill{oldSkill}, coord.activeSkills)
	require.Equal(t, []*skills.SkillState{{Name: "old-skill", State: skills.StateNormal}}, coord.skillStates)
	require.Equal(t, agentsBefore, cfg.Config().Agents)
	require.NotContains(t, cfg.Config().Agents, "helper")
	require.Empty(t, coord.agentConfigs)
}

func TestMergeSkillsPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		userPaths []string
		plugins   []*plugin.Plugin
		want      []string
	}{
		{
			name:      "nil plugins",
			userPaths: []string{"/user/skills"},
			plugins:   nil,
			want:      []string{"/user/skills"},
		},
		{
			name:      "empty user paths and no plugins",
			userPaths: nil,
			plugins:   nil,
			want:      nil,
		},
		{
			name:      "plugin with empty SkillsPath is skipped",
			userPaths: []string{"/user/skills"},
			plugins:   []*plugin.Plugin{{Name: "no-skills", SkillsPath: ""}},
			want:      []string{"/user/skills"},
		},
		{
			name:      "plugin skills paths appended",
			userPaths: []string{"/user/skills"},
			plugins: []*plugin.Plugin{
				{Name: "p1", SkillsPath: "/plugins/p1/skills"},
				{Name: "p2", SkillsPath: "/plugins/p2/skills"},
			},
			want: []string{"/user/skills", "/plugins/p1/skills", "/plugins/p2/skills"},
		},
		{
			name:      "mixed plugins with and without skills",
			userPaths: []string{"/a", "/b"},
			plugins: []*plugin.Plugin{
				{Name: "has-skills", SkillsPath: "/plugins/x/skills"},
				{Name: "no-skills", SkillsPath: ""},
				{Name: "also-has", SkillsPath: "/plugins/y/skills"},
			},
			want: []string{"/a", "/b", "/plugins/x/skills", "/plugins/y/skills"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := mergeSkillsPaths(tt.userPaths, tt.plugins)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestTrustedReadPathsIncludesCommandDirectories(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Options: &config.Options{
			ProjectDirectory: "/project/.anvil",
			SkillsPaths:      []string{"/user/skills"},
		},
	}
	plugins := []*plugin.Plugin{{Name: "p1", SkillsPath: "/plugins/p1/skills", CommandsPath: "/plugins/p1/commands"}}

	got := trustedReadPaths(cfg, plugins)
	require.Contains(t, got, "/user/skills")
	require.Contains(t, got, "/plugins/p1/skills")
	require.Contains(t, got, filepath.Join("/project/.anvil", "commands"))
	require.Contains(t, got, "/plugins/p1/commands")
}

func TestGetProviderOptionsReasoningEffortCustomProvider(t *testing.T) {
	t.Parallel()
	// Custom local providers (lmstudio, ollama, omlx, litellm, llamacpp)
	// go through the OpenAI-compat client and must receive the selected
	// reasoning effort like any other OpenAI-compatible provider.
	for _, providerType := range []string{"litellm", "llamacpp", "lmstudio", "ollama", "omlx"} {
		t.Run(providerType, func(t *testing.T) {
			t.Parallel()
			require.True(t, discover.IsKnownCustomProvider(providerType))
			model := Model{
				CatwalkCfg: catwalk.Model{
					ID:              "qwen/qwen3-8b",
					CanReason:       true,
					ReasoningLevels: []string{"low", "medium", "high"},
				},
				ModelCfg: config.SelectedModel{
					Provider:        "local",
					Model:           "qwen/qwen3-8b",
					ReasoningEffort: "high",
				},
			}
			providerCfg := config.ProviderConfig{ID: "local", Type: catwalk.Type(providerType)}

			opts := getProviderOptions(model, providerCfg)

			raw, ok := opts[openaicompat.Name]
			require.True(t, ok, "options should be keyed under openaicompat.Name for type %q", providerType)
			parsed, ok := raw.(*openaicompat.ProviderOptions)
			require.True(t, ok)
			require.NotNil(t, parsed.ReasoningEffort)
			assert.Equal(t, "high", string(*parsed.ReasoningEffort))
		})
	}
}

func TestGetProviderOptionsReasoningEffortFallback(t *testing.T) {
	t.Parallel()

	model := Model{
		CatwalkCfg: catwalk.Model{
			ID:              "glm-5.2",
			CanReason:       true,
			ReasoningLevels: []string{"high", "max"},
		},
		ModelCfg: config.SelectedModel{
			Provider: "zai",
		},
	}
	providerCfg := config.ProviderConfig{
		ID:   string(catwalk.InferenceProviderZAI),
		Type: openaicompat.Name,
	}

	opts := getProviderOptions(model, providerCfg)

	raw, ok := opts[openaicompat.Name]
	require.True(t, ok)
	parsed, ok := raw.(*openaicompat.ProviderOptions)
	require.True(t, ok)
	require.NotNil(t, parsed.ReasoningEffort)
	assert.Equal(t, "high", string(*parsed.ReasoningEffort))

	thinking, ok := parsed.ExtraBody["thinking"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "enabled", thinking["type"])
}

// TestNewCoordinatorDoesNotBlockOnMCPInit verifies that NewCoordinator returns
// without waiting for MCP initialisation to complete. This is a deterministic
// regression test: MCP init is armed (so WaitForInit would block) but
// Initialize is never called (so initDone is never closed). NewCoordinator
// must return within the safety timeout regardless, because the startup build
// passes waitForMCP=false to buildAgent.
//
// Do NOT add t.Parallel() — this test mutates toolsmcp package-level state.
func TestNewCoordinatorDoesNotBlockOnMCPInit(t *testing.T) {
	const (
		providerID = "openai-compat-test"
		modelID    = "test-model"
	)

	// Reset toolsmcp package state before and after the test so that the armed
	// channel does not bleed into subsequent tests.
	toolsmcp.ResetInitForTest()
	t.Cleanup(toolsmcp.ResetInitForTest)

	// Arm MCP init without ever calling Initialize: WaitForInit will block on
	// the initDone channel until the context is cancelled. A coordinator built
	// with waitForMCP=true would hang here.
	toolsmcp.ArmInit()

	env := testEnv(t)

	cfg, err := config.Init(env.workingDir, "", false)
	require.NoError(t, err)

	// Configure a minimal openai-compat provider with a model so that
	// buildAgentModels succeeds without network calls.
	providerCfg := config.ProviderConfig{
		ID:   providerID,
		Type: openaicompat.Name,
		Models: []catwalk.Model{{
			ID:               modelID,
			ContextWindow:    10000,
			DefaultMaxTokens: 1000,
		}},
	}
	cfg.Config().Providers.Set(providerID, providerCfg)
	cfg.Config().Models = map[config.SelectedModelType]config.SelectedModel{
		config.SelectedModelTypeLarge: {Provider: providerID, Model: modelID},
		config.SelectedModelTypeSmall: {Provider: providerID, Model: modelID},
	}

	// Use a context with a deadline beyond the safety timeout so that a
	// blocked WaitForInit goroutine is eventually unblocked and cleaned up if
	// the test times out.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	type coordinatorResult struct {
		c   Coordinator
		err error
	}
	done := make(chan coordinatorResult, 1)
	go func() {
		c, buildErr := NewCoordinator(
			ctx,
			cfg,
			env.sessions,
			env.messages,
			env.permissions,
			*env.filetracker,
			nil, // lspManager — unused during construction.
			nil, // notify — unused during construction.
			nil, // jobEvents — notifications disabled.
			nil, // jobArchive — no persisted job fallbacks.
			nil, // onIdle — no waker.
			nil, // jobWakeEnabled — never wakes.
			nil, // usageRecorder — no usage rows.
		)
		done <- coordinatorResult{c, buildErr}
	}()

	const safetyTimeout = 10 * time.Second
	select {
	case res := <-done:
		// NewCoordinator returned before MCP init completed: the startup
		// build correctly skips WaitForInit.
		require.NoError(t, res.err, "NewCoordinator should succeed, not just return quickly with an error")
	case <-time.After(safetyTimeout):
		t.Fatal("NewCoordinator blocked for >10s while MCP init was pending — likely regressed to waiting for MCP init at startup")
	}
}

func TestSkillsUsageParity(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		allowed, disabled []string
		want              bool
	}{
		"nil":              {nil, nil, true},
		"wildcard":         {[]string{"*"}, nil, true},
		"empty":            {[]string{}, nil, false},
		"include view":     {[]string{"view", "bash"}, nil, true},
		"include other":    {[]string{"bash"}, nil, false},
		"exclude view":     {[]string{"!view"}, nil, false},
		"exclude other":    {[]string{"!bash"}, nil, true},
		"mixed":            {[]string{"view", "!bash"}, nil, true},
		"global disabled":  {nil, []string{"view"}, false},
		"include disabled": {[]string{"view"}, []string{"view"}, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			cfg.Config().Options.DisabledTools = tt.disabled
			cfg.Config().Options.ContextPaths = nil
			cfg.Config().MCP = nil
			c := &coordinator{cfg: cfg}
			for _, agentName := range []string{config.AgentOrchestrator, "fixer"} {
				for _, allowedSkills := range [][]string{nil, {}} {
					agentCfg := config.Agent{ID: agentName, AllowedTools: tt.allowed, AllowedSkills: allowedSkills}
					active := []*skills.Skill{{Name: "example", Description: "Example skill", SkillFilePath: "/private/example/SKILL.md"}}
					builtTools, _, err := c.buildToolsWithState(t.Context(), agentCfg, 1, active, active, nil, nil, nil)
					require.NoError(t, err)
					hasView := false
					for _, tool := range builtTools {
						hasView = hasView || tool.Info().Name == tools.ViewToolName
					}
					require.Equal(t, tt.want, hasView)
					p, err := c.buildPromptWithState(agentName, agentCfg, 1, active, nil, nil, nil)
					require.NoError(t, err)
					built, err := p.Build(t.Context(), "test", "test", cfg)
					require.NoError(t, err)
					require.Equal(t, hasView, strings.Contains(built, "<skills_usage>"), agentName)
					require.Equal(t, hasView && agentName == config.AgentOrchestrator, strings.Contains(built, "LOAD MATCHING SKILLS"), agentName)
					require.Equal(t, allowedSkills == nil, strings.Contains(built, "</available_skills>"))
					require.Contains(t, built, "never authorizes delegation, pushes or pull requests")
					require.Contains(t, built, "\n<git_workflow>\n", agentName)
					require.Contains(t, built, "In a linked worktree you are authorized to commit as you go.", agentName)
					require.NotContains(t, built, "<location>")
					require.NotContains(t, built, "/private/example")
				}
			}
		})
	}
}

func TestCoordinatorWaitBackgroundJobsForwards(t *testing.T) {
	orch := &waitingSessionAgent{}
	c := &coordinator{orchestrator: orch, admission: newAdmission(t.Context())}
	c.WaitBackgroundJobs()
	require.True(t, orch.waited)
}

type waitingSessionAgent struct {
	mockSessionAgent
	waited bool
}

func (a *waitingSessionAgent) WaitBackgroundJobs() { a.waited = true }

func TestJobToolNamesCoversRegisteredJobTools(t *testing.T) {
	t.Parallel()
	cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	cfg.Config().MCP = nil
	c := &coordinator{cfg: cfg}
	builtTools, _, err := c.buildToolsWithState(t.Context(), config.Agent{ID: "all"}, 1, nil, nil, nil, nil, nil)
	require.NoError(t, err)

	var registered []string
	for _, tool := range builtTools {
		if name := tool.Info().Name; strings.HasPrefix(name, "job_") {
			registered = append(registered, name)
		}
	}
	require.ElementsMatch(t, tools.JobToolNames(), registered,
		"every job_* tool must be listed in tools.JobToolNames so agents with bash get it")
}

func TestWithHerdrTabReachesTheBashTool(t *testing.T) {
	t.Setenv("HERDR_TAB_ID", "")
	require.NoError(t, os.Unsetenv("HERDR_TAB_ID"))
	cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	cfg.Config().MCP = nil
	c := &coordinator{cfg: cfg}
	WithHerdrTab(func(root string) string { return "tab-of-" + root })(c)
	builtTools, _, err := c.buildToolsWithState(t.Context(), config.Agent{ID: "all"}, 1, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	i := slices.IndexFunc(builtTools, func(tool fantasy.AgentTool) bool { return tool.Info().Name == tools.BashToolName })
	require.NotEqual(t, -1, i)

	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, "root-1")
	resp, err := builtTools[i].Run(ctx, fantasy.ToolCall{
		ID: "call-1", Name: tools.BashToolName,
		Input: `{"description":"print tab","command":"echo \"$HERDR_TAB_ID\""}`,
	})
	require.NoError(t, err)
	var meta tools.BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.Equal(t, "tab-of-root-1", strings.TrimSpace(meta.Output))
}

func TestBuildToolsAutoGrantsJobTools(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		allowed, disabled []string
		// want lists the bash and job tools the agent gets.
		want []string
	}{
		"bash only": {
			allowed: []string{tools.BashToolName},
			want:    append([]string{tools.BashToolName}, tools.JobToolNames()...),
		},
		"globally disabled job_kill": {
			allowed:  []string{tools.BashToolName},
			disabled: []string{tools.JobKillToolName},
			want:     []string{tools.BashToolName, tools.JobOutputToolName, tools.JobListToolName},
		},
		"globally disabled bash": {
			allowed:  []string{tools.BashToolName},
			disabled: []string{tools.BashToolName},
			want:     tools.JobToolNames(),
		},
		"without bash": {
			allowed: []string{tools.ViewToolName},
		},
		"job tool excluded by name": {
			allowed: []string{"!" + tools.JobKillToolName},
			want:    []string{tools.BashToolName, tools.JobOutputToolName, tools.JobListToolName},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			cfg.Config().Options.DisabledTools = tt.disabled
			cfg.Config().MCP = nil
			c := &coordinator{cfg: cfg}
			agentCfg := config.Agent{ID: "fixer", AllowedTools: tt.allowed}
			builtTools, _, err := c.buildToolsWithState(t.Context(), agentCfg, 1, nil, nil, nil, nil, nil)
			require.NoError(t, err)
			var names []string
			for _, tool := range builtTools {
				if name := tool.Info().Name; name == tools.BashToolName || slices.Contains(tools.JobToolNames(), name) {
					names = append(names, name)
				}
			}
			require.ElementsMatch(t, tt.want, names)
			if slices.Equal(tt.allowed, []string{tools.BashToolName}) {
				require.Len(t, builtTools, len(tt.want), "bash brings only the job tools")
			}
		})
	}
}

// TestBuildToolsWarnsOnInvalidAllowedTools isn't parallel because it
// swaps the default logger.
func TestBuildToolsWarnsOnInvalidAllowedTools(t *testing.T) {
	const warning = "Invalid AllowedTools filter for agent"
	tests := map[string]struct {
		allowed  []string
		wantWarn bool
		wantBash bool
	}{
		"valid filter":                    {allowed: []string{tools.ViewToolName}},
		"invalid filter allows all tools": {allowed: []string{tools.ViewToolName, "!" + tools.BashToolName}, wantWarn: true, wantBash: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(logger) })
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			cfg.Config().MCP = nil
			c := &coordinator{cfg: cfg}
			builtTools, _, err := c.buildToolsWithState(t.Context(), config.Agent{ID: "fixer", AllowedTools: tt.allowed}, 1, nil, nil, nil, nil, nil)
			require.NoError(t, err)
			require.Equal(t, tt.wantWarn, strings.Contains(logs.String(), warning), logs.String())
			hasBash := slices.ContainsFunc(builtTools, func(tool fantasy.AgentTool) bool { return tool.Info().Name == tools.BashToolName })
			require.Equal(t, tt.wantBash, hasBash)
		})
	}
}

func TestBuildToolsTaskToolFollowsDelegates(t *testing.T) {
	t.Parallel()
	withDelegates := map[string]prompt.AgentMD{"fixer": {Name: "fixer", DelegatesTo: []string{"explorer"}}}
	withoutDelegates := map[string]prompt.AgentMD{"fixer": {Name: "fixer"}}
	tests := map[string]struct {
		agentID  string
		depth    int
		agentMDs map[string]prompt.AgentMD
		want     bool
	}{
		"orchestrator at depth 3":          {agentID: config.AgentOrchestrator, depth: 3, want: true},
		"orchestrator at depth 2":          {agentID: config.AgentOrchestrator, depth: 2, want: true},
		"orchestrator at depth 1":          {agentID: config.AgentOrchestrator, depth: 1},
		"specialist with delegates":        {agentID: "fixer", depth: 2, agentMDs: withDelegates, want: true},
		"specialist with delegates deep":   {agentID: "fixer", depth: 1, agentMDs: withDelegates},
		"specialist without delegates":     {agentID: "fixer", depth: 2, agentMDs: withoutDelegates},
		"specialist without an agent file": {agentID: "fixer", depth: 2},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			cfg.Config().MCP = nil
			c := &coordinator{cfg: cfg}
			agentCfg := config.Agent{ID: tt.agentID, AllowedTools: []string{TaskToolName, tools.ViewToolName}}
			builtTools, _, err := c.buildToolsWithState(t.Context(), agentCfg, tt.depth, nil, nil, nil, tt.agentMDs, nil)
			require.NoError(t, err)
			var names []string
			for _, tool := range builtTools {
				names = append(names, tool.Info().Name)
			}
			if tt.want {
				require.Equal(t, []string{TaskToolName, tools.ViewToolName}, names)
			} else {
				require.Equal(t, []string{tools.ViewToolName}, names)
			}
		})
	}
}

// TestBuildToolsAppliesAllowedMCP connects real MCP servers, so it must not
// run in parallel.
func TestBuildToolsAppliesAllowedMCP(t *testing.T) {
	const (
		eager     = "test-tools-eager"
		lazy      = "test-tools-lazy"
		eagerPing = "mcp_" + eager + "_ping"
		call      = tools.CallMCPToolToolName
		describe  = tools.DescribeMCPToolToolName
		search    = tools.SearchMCPToolsToolName
	)
	// An Anthropic OAuth coordinator built by an earlier test turns on the
	// PascalCase tool names globally.
	renamed := toolsmcp.OAuthRenameEnabled()
	toolsmcp.SetOAuthRename(false)
	t.Cleanup(func() { toolsmcp.SetOAuthRename(renamed) })
	cfg := connectMCPServers(t, map[string]string{eager: "", lazy: ""}, lazy)
	c := &coordinator{cfg: cfg}
	tests := map[string]struct {
		allowedMCP map[string][]string
		want       []string
	}{
		"no restrictions": {
			want: []string{call, describe, eagerPing, search, tools.ViewToolName},
		},
		"none allowed": {
			allowedMCP: map[string][]string{},
			want:       []string{tools.ViewToolName},
		},
		"whole eager server": {
			allowedMCP: map[string][]string{eager: nil},
			want:       []string{eagerPing, tools.ViewToolName},
		},
		"listed eager tool": {
			allowedMCP: map[string][]string{eager: {"ping"}},
			want:       []string{eagerPing, tools.ViewToolName},
		},
		"other eager tool": {
			allowedMCP: map[string][]string{eager: {"other"}},
			want:       []string{tools.ViewToolName},
		},
		// A lazy server goes through the catalogue, which filters its
		// tools with the same allowed() as the eager cases (see
		// TestTheCatalogueResolvesOnlyTheToolsAllowedMCPNames).
		"lazy server": {
			allowedMCP: map[string][]string{lazy: {"ping"}},
			want:       []string{call, describe, search, tools.ViewToolName},
		},
		"unknown server": {
			allowedMCP: map[string][]string{"missing": nil},
			want:       []string{tools.ViewToolName},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			agentCfg := config.Agent{ID: "fixer", AllowedTools: []string{tools.ViewToolName}, AllowedMCP: tt.allowedMCP}
			builtTools, _, err := c.buildToolsWithState(t.Context(), agentCfg, 1, nil, nil, nil, nil, nil)
			require.NoError(t, err)
			var names []string
			for _, tool := range builtTools {
				names = append(names, tool.Info().Name)
			}
			require.Equal(t, tt.want, names)
		})
	}
}

const (
	reloadTestProvider = "openai-compat-test"
	reloadTestModel    = "test-model"
)

// newReloadTestCoordinator builds a real coordinator against a provider that
// needs no network, with one plugin providing the "helper" agent. It
// returns the coordinator and the plugin directory. Each setup runs on the
// config before the coordinator is built.
func newReloadTestCoordinator(t *testing.T, env fakeEnv, setup ...func(*config.ConfigStore)) (*coordinator, string) {
	t.Helper()
	return newReloadTestCoordinatorUntil(t, t.Context(), env, setup...)
}

// newReloadTestCoordinatorUntil is newReloadTestCoordinator with a
// lifetime that ends with ctx.
func newReloadTestCoordinatorUntil(t *testing.T, ctx context.Context, env fakeEnv, setup ...func(*config.ConfigStore)) (*coordinator, string) {
	t.Helper()
	cfg, err := config.Init(env.workingDir, "", false)
	require.NoError(t, err)
	cfg.Config().Providers.Set(reloadTestProvider, config.ProviderConfig{
		ID:   reloadTestProvider,
		Type: openaicompat.Name,
		Models: []catwalk.Model{{
			ID:               reloadTestModel,
			ContextWindow:    10000,
			DefaultMaxTokens: 1000,
		}},
	})
	cfg.Config().Models = map[config.SelectedModelType]config.SelectedModel{
		config.SelectedModelTypeLarge: {Provider: reloadTestProvider, Model: reloadTestModel},
		config.SelectedModelTypeSmall: {Provider: reloadTestProvider, Model: reloadTestModel},
	}
	pluginDir := filepath.Join(t.TempDir(), "plug")
	agentsDir := filepath.Join(pluginDir, "agents")
	require.NoError(t, os.MkdirAll(agentsDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(agentsDir, "helper.md"), []byte("---\nrole: helps\n---\nHelp.\n"), 0o644))
	cfg.Config().Plugins = []config.PluginConfig{{Path: pluginDir}}
	for _, fn := range setup {
		fn(cfg)
	}

	coord, err := NewCoordinator(ctx, cfg, env.sessions, env.messages, env.permissions,
		*env.filetracker, nil, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	c := coord.(*coordinator)
	require.Contains(t, c.agentConfigs, "helper")
	return c, pluginDir
}

func (c *coordinator) setOrchestratorForTest(orch SessionAgent) {
	c.orchestratorMu.Lock()
	defer c.orchestratorMu.Unlock()
	c.orchestrator = orch
}

func (c *coordinator) isPausedForTest() bool {
	c.admitMu.Lock()
	defer c.admitMu.Unlock()
	return c.pauses > 0
}

func TestPauseBlocksNewRunsUntilResume(t *testing.T) {
	t.Parallel()
	c := &coordinator{sessions: testEnv(t).sessions}

	resume, err := c.Pause(t.Context(), time.Second)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), "s", "hi")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Run was admitted during a pause: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	resume()
	select {
	case err := <-done:
		// Admitted: it gets as far as UpdateModels, which fails on the
		// bare coordinator.
		require.ErrorIs(t, err, errOrchestratorAgentNotConfigured)
	case <-time.After(10 * time.Second):
		t.Fatal("Run was not admitted after resume")
	}
}

func TestPauseWaitsForRunInUpdateModels(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	orch := newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("ok"), nil
	})
	orch.setModels = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	c.setOrchestratorForTest(orch)

	runDone := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), "s", "hi")
		runDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("Run never reached UpdateModels")
	}

	type pauseResult struct {
		resume func()
		err    error
	}
	pauseDone := make(chan pauseResult, 1)
	go func() {
		resume, err := c.Pause(t.Context(), 10*time.Second)
		pauseDone <- pauseResult{resume, err}
	}()
	select {
	case <-pauseDone:
		t.Fatal("Pause returned while a run was still preparing")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	require.NoError(t, <-runDone)
	res := <-pauseDone
	require.NoError(t, res.err)
	res.resume()
}

func TestPauseTimesOutWithErrBusyAndUnpauses(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	release, err := c.admit(t.Context())
	require.NoError(t, err)

	_, err = c.Pause(t.Context(), 50*time.Millisecond)
	require.ErrorIs(t, err, ErrBusy)
	require.False(t, c.isPausedForTest())

	// New runs are admitted again straight away.
	again, err := c.admit(t.Context())
	require.NoError(t, err)
	again()
	release()
}

func TestPauseNestedPausesResumeTogether(t *testing.T) {
	t.Parallel()
	c := &coordinator{}
	first, err := c.Pause(t.Context(), time.Second)
	require.NoError(t, err)
	second, err := c.Pause(t.Context(), time.Second)
	require.NoError(t, err)

	first()
	first()
	require.True(t, c.isPausedForTest())
	second()
	require.False(t, c.isPausedForTest())
}

func TestPauseWaitingRunsReturnOnCancel(t *testing.T) {
	t.Parallel()
	c := &coordinator{sessions: testEnv(t).sessions}
	resume, err := c.Pause(t.Context(), time.Second)
	require.NoError(t, err)
	defer resume()

	ctx, cancel := context.WithCancel(t.Context())
	errs := make(chan error, 3)
	go func() {
		_, err := c.Run(ctx, "s", "hi")
		errs <- err
	}()
	go func() {
		_, err := c.RunWake(ctx, "s", func() bool { return true })
		errs <- err
	}()
	go func() {
		errs <- c.Summarize(ctx, "s")
	}()
	cancel()
	for range 3 {
		select {
		case err := <-errs:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(10 * time.Second):
			t.Fatal("a paused run ignored its cancelled context")
		}
	}
}

func TestPauseNestedSubagentDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)

	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)

	sub := newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("sub done"), nil
	})
	type pauseResult struct {
		resume func()
		err    error
	}
	pauseDone := make(chan pauseResult, 1)
	toolResp := make(chan fantasy.ToolResponse, 1)
	orch := newMockAgent(reloadTestProvider, 1000, func(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		go func() {
			resume, err := c.Pause(context.Background(), 10*time.Second)
			pauseDone <- pauseResult{resume, err}
		}()
		if !assert.Eventually(t, c.isPausedForTest, 10*time.Second, time.Millisecond) {
			return nil, errors.New("pause never started")
		}

		// UpdateModels reset the cache at the start of this run, so seed
		// the sub-agent now rather than building a real one.
		c.agents.Set("helper|2", sub)
		task, err := c.taskTool(ctx, config.AgentOrchestrator, 3)
		if err != nil {
			return nil, err
		}
		toolCtx := context.WithValue(ctx, tools.SessionIDContextKey, call.SessionID)
		toolCtx = context.WithValue(toolCtx, tools.MessageIDContextKey, "msg-1")
		resp, err := task.Run(toolCtx, fantasy.ToolCall{
			ID:    "call-1",
			Name:  TaskToolName,
			Input: `{"prompt":"do it","subagent_type":"helper","description":"Sub"}`,
		})
		if err != nil {
			return nil, err
		}
		toolResp <- resp
		return agentResultWithText("ok"), nil
	})
	c.setOrchestratorForTest(orch)

	runDone := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), parent.ID, "delegate")
		runDone <- err
	}()
	select {
	case err := <-runDone:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("nested sub-agent deadlocked behind a pending pause")
	}
	resp := <-toolResp
	require.False(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "sub done")
	res := <-pauseDone
	require.NoError(t, res.err)
	res.resume()
}

func TestReloadPluginsConcurrentWithTaskToolAndSubagentBuild(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	ctx := t.Context()

	task, err := c.taskTool(ctx, config.AgentOrchestrator, 3)
	require.NoError(t, err)

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 5 {
			_, err := c.ReloadPlugins(ctx)
			assert.NoError(t, err)
		}
	})
	wg.Go(func() {
		for range 20 {
			resp, err := task.Run(ctx, fantasy.ToolCall{
				ID:    "call-1",
				Name:  TaskToolName,
				Input: `{"prompt":"do it","subagent_type":"nope"}`,
			})
			assert.NoError(t, err)
			assert.True(t, resp.IsError)
			assert.Contains(t, resp.Content, "helper")
		}
	})
	wg.Go(func() {
		for range 5 {
			_, err := c.getOrBuildAgent(ctx, "helper", 2, "")
			assert.NoError(t, err)
		}
	})
	wg.Wait()
}

func TestReloadPluginsDropsStaleSubagentBuild(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)

	c.orchestratorMu.RLock()
	gen := c.agentsGen
	c.orchestratorMu.RUnlock()

	_, err := c.ReloadPlugins(t.Context())
	require.NoError(t, err)

	stale := newMockAgent(reloadTestProvider, 1000, nil)
	require.False(t, c.cacheAgent("helper|2", gen, stale))
	_, ok := c.agents.Get("helper|2")
	require.False(t, ok, "a build started before the reload was cached")

	c.orchestratorMu.RLock()
	gen = c.agentsGen
	c.orchestratorMu.RUnlock()
	require.True(t, c.cacheAgent("helper|2", gen, stale))
}

func TestReloadPluginsReportsPluginWarnings(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, pluginDir := newReloadTestCoordinator(t, env)

	brokenMD := filepath.Join(pluginDir, "agents", "broken.md")
	require.NoError(t, os.WriteFile(brokenMD, []byte("---\ntools: [unclosed\n---\nBody.\n"), 0o644))
	badPlugin := filepath.Join(t.TempDir(), "bad")
	require.NoError(t, os.MkdirAll(badPlugin, 0o755))
	badManifest := filepath.Join(badPlugin, "anvil-plugin.json")
	require.NoError(t, os.WriteFile(badManifest, []byte("{not json"), 0o644))
	c.cfg.Config().Plugins = append(c.cfg.Config().Plugins, config.PluginConfig{Path: badPlugin})

	warnings, err := c.ReloadPlugins(t.Context())
	require.NoError(t, err)
	paths := make([]string, 0, len(warnings))
	for _, w := range warnings {
		require.Error(t, w.Err)
		paths = append(paths, w.Path)
	}
	require.ElementsMatch(t, []string{badManifest, brokenMD}, paths)
	require.Contains(t, c.agentConfigs, "helper")
	require.NotContains(t, c.agentConfigs, "broken")
	require.Contains(t, c.cfg.Config().Agents, "helper")
}

// TestRefreshMCPTools seeds the global MCP state, so it must not run in
// parallel.
func TestRefreshMCPTools(t *testing.T) {
	cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
	require.NoError(t, err)
	c := &coordinator{cfg: cfg, agentConfigs: map[string]config.Agent{}}

	const connected = "test-refresh-connected"
	toolsmcp.SetStateForTest(connected, toolsmcp.StateConnected)
	t.Cleanup(func() { toolsmcp.DeleteStateForTest(connected) })
	require.ErrorIs(t, c.RefreshMCPTools(t.Context(), connected), errOrchestratorAgentNotConfigured)

	toolsmcp.SetToolsForTest(connected, &toolsmcp.Tool{Name: "ping"})
	t.Cleanup(func() { toolsmcp.DeleteToolsForTest(connected) })
	orch := &toolRecordingSessionAgent{}
	c.agentConfigs[config.AgentOrchestrator] = config.Agent{ID: config.AgentOrchestrator}
	c.orchestrator = orch
	require.NoError(t, c.RefreshMCPTools(t.Context(), connected))
	require.NotEmpty(t, orch.tools, "the rebuilt tools reach the orchestrator")
}

type toolRecordingSessionAgent struct {
	mockSessionAgent
	tools []fantasy.AgentTool
}

func (a *toolRecordingSessionAgent) SetTools(tools []fantasy.AgentTool) { a.tools = tools }

func TestGetProviderOptionsTopKExtraBody(t *testing.T) {
	// "ollama" has a registered discover.Enricher, so it is treated as a
	// known custom provider speaking openai-compat.
	knownCustomProviderCfg := config.ProviderConfig{ID: "ollama", Type: "ollama"}

	t.Run("model top_k is injected into extra_body for known custom providers", func(t *testing.T) {
		model := Model{
			CatwalkCfg: catwalk.Model{ID: "llama3"},
			ModelCfg:   config.SelectedModel{Provider: "ollama", TopK: ptr(int64(40))},
		}

		opts := getProviderOptions(model, knownCustomProviderCfg)

		raw, ok := opts[openaicompat.Name]
		require.True(t, ok)
		parsed, ok := raw.(*openaicompat.ProviderOptions)
		require.True(t, ok)
		topK, ok := parsed.ExtraBody["top_k"].(int64)
		require.True(t, ok)
		assert.Equal(t, int64(40), topK)
	})

	t.Run("falls back to catwalk top_k when the model config has none", func(t *testing.T) {
		model := Model{
			CatwalkCfg: catwalk.Model{
				ID:      "llama3",
				Options: catwalk.ModelOptions{TopK: ptr(int64(64))},
			},
			ModelCfg: config.SelectedModel{Provider: "ollama"},
		}

		opts := getProviderOptions(model, knownCustomProviderCfg)

		raw, ok := opts[openaicompat.Name]
		require.True(t, ok)
		parsed, ok := raw.(*openaicompat.ProviderOptions)
		require.True(t, ok)
		topK, ok := parsed.ExtraBody["top_k"].(int64)
		require.True(t, ok)
		assert.Equal(t, int64(64), topK)
	})

	t.Run("does not set extra_body when no top_k is configured anywhere", func(t *testing.T) {
		model := Model{
			CatwalkCfg: catwalk.Model{ID: "llama3"},
			ModelCfg:   config.SelectedModel{Provider: "ollama"},
		}

		opts := getProviderOptions(model, knownCustomProviderCfg)

		raw, ok := opts[openaicompat.Name]
		require.True(t, ok)
		parsed, ok := raw.(*openaicompat.ProviderOptions)
		require.True(t, ok)
		_, hasTopK := parsed.ExtraBody["top_k"]
		assert.False(t, hasTopK)
	})

	t.Run("does not overwrite an explicitly configured extra_body.top_k", func(t *testing.T) {
		model := Model{
			CatwalkCfg: catwalk.Model{ID: "llama3"},
			ModelCfg: config.SelectedModel{
				Provider: "ollama",
				TopK:     ptr(int64(40)),
				ProviderOptions: map[string]any{
					"extra_body": map[string]any{"top_k": 7},
				},
			},
		}

		opts := getProviderOptions(model, knownCustomProviderCfg)

		raw, ok := opts[openaicompat.Name]
		require.True(t, ok)
		parsed, ok := raw.(*openaicompat.ProviderOptions)
		require.True(t, ok)
		assert.EqualValues(t, 7, parsed.ExtraBody["top_k"])
	})

	t.Run("is not injected for providers outside the known-custom-provider default branch", func(t *testing.T) {
		model := Model{
			CatwalkCfg: catwalk.Model{ID: "glm-5.2"},
			ModelCfg:   config.SelectedModel{Provider: "zai", TopK: ptr(int64(40))},
		}
		providerCfg := config.ProviderConfig{ID: string(catwalk.InferenceProviderZAI), Type: openaicompat.Name}

		opts := getProviderOptions(model, providerCfg)

		raw, ok := opts[openaicompat.Name]
		require.True(t, ok)
		parsed, ok := raw.(*openaicompat.ProviderOptions)
		require.True(t, ok)
		_, hasTopK := parsed.ExtraBody["top_k"]
		assert.False(t, hasTopK)
	})
}

func TestGetProviderOptionsMalformedFallback(t *testing.T) {
	model := Model{
		CatwalkCfg: catwalk.Model{ID: "llama3"},
		ModelCfg: config.SelectedModel{
			Provider:        "ollama",
			TopK:            ptr(int64(40)),
			ProviderOptions: map[string]any{"user": 5.0},
		},
	}
	providerCfg := config.ProviderConfig{ID: "test", Type: "ollama"}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	opts := getProviderOptions(model, providerCfg)

	require.Contains(t, logs.String(), "falling back to top_k only")
	require.NotContains(t, logs.String(), "this should never happen", "the top_k-only fallback parses")
	raw, ok := opts[openaicompat.Name]
	require.True(t, ok, "malformed provider_options should still fall back to top_k")
	parsed, ok := raw.(*openaicompat.ProviderOptions)
	require.True(t, ok)

	// The malformed fields are dropped; only the injected top_k survives.
	assert.Nil(t, parsed.User)
	assert.Nil(t, parsed.ReasoningEffort)
	require.Len(t, parsed.ExtraBody, 1)
	topK, ok := parsed.ExtraBody["top_k"].(int64)
	require.True(t, ok)
	assert.Equal(t, int64(40), topK)
}

func TestCallTopK(t *testing.T) {
	knownCustomProviderCfg := config.ProviderConfig{ID: "ollama", Type: "ollama"}

	tests := []struct {
		name        string
		providerCfg config.ProviderConfig
		want        *int64
	}{
		{
			name:        "suppressed for known custom providers",
			providerCfg: knownCustomProviderCfg,
			want:        nil,
		},
		{
			name:        "passed through for openai-compat hosted providers",
			providerCfg: config.ProviderConfig{ID: "zai", Type: openaicompat.Name},
			want:        ptr(int64(40)),
		},
		{
			name:        "passed through for anthropic",
			providerCfg: config.ProviderConfig{ID: "anthropic", Type: catwalk.Type(anthropic.Name)},
			want:        ptr(int64(40)),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := callTopK(tc.providerCfg, ptr(int64(40)))
			if tc.want == nil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, *tc.want, *got)
		})
	}

	t.Run("nil input stays nil regardless of provider", func(t *testing.T) {
		assert.Nil(t, callTopK(knownCustomProviderCfg, nil))
		assert.Nil(t, callTopK(config.ProviderConfig{Type: openaicompat.Name}, nil))
	})
}

func ptr[T any](v T) *T { return &v }

// Not parallel: NewCoordinator reads MCP package state.
func TestBuildAgentChecksDiagramsOnlyForTheOrchestratorWithDiagramFixOn(t *testing.T) {
	const (
		providerID = "openai-compat-test"
		modelID    = "test-model"
	)
	off := false
	tests := map[string]struct {
		depth      int
		diagramFix *bool
		want       bool
	}{
		"orchestrator":                 {depth: 3, want: true},
		"orchestrator with fix off":    {depth: 3, diagramFix: &off},
		"subagent":                     {depth: 2},
		"subagent with fix left unset": {depth: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			env := testEnv(t)
			cfg, err := config.Init(env.workingDir, "", false)
			require.NoError(t, err)
			cfg.Config().Providers.Set(providerID, config.ProviderConfig{
				ID:     providerID,
				Type:   openaicompat.Name,
				Models: []catwalk.Model{{ID: modelID, ContextWindow: 10000, DefaultMaxTokens: 1000}},
			})
			cfg.Config().Models = map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {Provider: providerID, Model: modelID},
				config.SelectedModelTypeSmall: {Provider: providerID, Model: modelID},
			}
			cfg.Config().Options.TUI.DiagramFix = tc.diagramFix
			coord, err := NewCoordinator(t.Context(), cfg, env.sessions, env.messages, env.permissions,
				*env.filetracker, nil, nil, nil, nil, nil, nil, nil)
			require.NoError(t, err)

			built, err := coord.(*coordinator).buildAgent(t.Context(), config.AgentOrchestrator,
				config.Agent{ID: config.AgentOrchestrator}, tc.depth, false)
			require.NoError(t, err)
			require.Equal(t, tc.want, built.(*sessionAgent).checkDiagrams)
		})
	}
}

func TestOrchestratorPromptListsReachableMCPServers(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	c.cfg.Config().MCP = config.MCPs{
		"muninn": {Type: config.MCPStdio},
		"slack":  {Type: config.MCPHttp, Disabled: true},
	}
	helper := c.agentConfigs["helper"]
	helper.AllowedMCP = map[string][]string{"muninn": {"grep"}, "slack": nil}
	c.agentConfigs["helper"] = helper

	p, err := c.buildPrompt(config.AgentOrchestrator, c.agentConfigs[config.AgentOrchestrator], orchestratorDepth)
	require.NoError(t, err)
	built, err := p.Build(t.Context(), reloadTestProvider, reloadTestModel, c.cfg)
	require.NoError(t, err)

	require.Contains(t, built, "@helper\n- Role: helps\n- MCP servers: muninn (only grep)\n")
	require.Contains(t, built, "can reach every MCP server the task needs")
}

func TestBuildToolsWrapsSubAgentToolsOnlyForOptedInHooks(t *testing.T) {
	t.Parallel()
	topOnly := config.HookConfig{Command: "true"}
	optedIn := config.HookConfig{Command: "true", Subagents: true}
	tests := map[string]struct {
		depth       int
		hooks       []config.HookConfig
		wantWrapped bool
	}{
		"top-level agent with a top-only hook":   {depth: 3, hooks: []config.HookConfig{topOnly}, wantWrapped: true},
		"sub-agent with a top-only hook":         {depth: 2, hooks: []config.HookConfig{topOnly}},
		"sub-agent with an opted-in hook":        {depth: 2, hooks: []config.HookConfig{topOnly, optedIn}, wantWrapped: true},
		"nested sub-agent with an opted-in hook": {depth: 1, hooks: []config.HookConfig{optedIn}, wantWrapped: true},
		"top-level agent with no hooks":          {depth: 3},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Init(t.TempDir(), t.TempDir(), false)
			require.NoError(t, err)
			cfg.Config().MCP = nil
			cfg.Config().Hooks = map[string][]config.HookConfig{hooks.EventPreToolUse: tt.hooks}
			c := &coordinator{cfg: cfg}
			agentCfg := config.Agent{ID: "explorer", AllowedTools: []string{tools.BashToolName, tools.ViewToolName}}
			builtTools, _, err := c.buildToolsWithState(t.Context(), agentCfg, tt.depth, nil, nil, nil, nil, nil)
			require.NoError(t, err)
			for _, toolName := range []string{tools.BashToolName, tools.ViewToolName} {
				i := slices.IndexFunc(builtTools, func(tool fantasy.AgentTool) bool { return tool.Info().Name == toolName })
				require.NotEqual(t, -1, i, toolName)
				_, wrapped := builtTools[i].(*hookedTool)
				require.Equal(t, tt.wantWrapped, wrapped, toolName)
			}

			fetchTools := c.agenticFetchInnerTools(t.TempDir(), nil, tools.WebSearchBackend{})
			require.NotEmpty(t, fetchTools)
			wantFetchWrapped := slices.ContainsFunc(tt.hooks, func(h config.HookConfig) bool { return h.Subagents })
			for _, tool := range fetchTools {
				_, wrapped := tool.(*hookedTool)
				require.Equal(t, wantFetchWrapped, wrapped, tool.Info().Name)
			}
		})
	}
}

func TestAnUnwatchedRunFailureNotifiesWithTheSessionTitle(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		known     bool
		wantTitle string
	}{
		"known session":   {known: true, wantTitle: "Turn"},
		"deleted session": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			env := testEnv(t)
			sessionID := "gone"
			if tc.known {
				sessionID = newTestSession(t, env).ID
			}
			broker := pubsub.NewBroker[notify.Notification]()
			t.Cleanup(broker.Shutdown)
			events := broker.Subscribe(t.Context())
			c := &coordinator{sessions: env.sessions, notify: broker}

			c.reportUnwatchedError(sessionID, errors.New("provider error"))
			var event pubsub.Event[notify.Notification]
			select {
			case event = <-events:
			case <-time.After(time.Second):
				t.Fatal("no notification was published")
			}
			require.Equal(t, pubsub.CreatedEvent, event.Type)
			require.Equal(t, notify.Notification{
				SessionID:    sessionID,
				SessionTitle: tc.wantTitle,
				Type:         notify.TypeRunFailed,
				Error:        "provider error",
			}, event.Payload)
		})
	}
}

func TestAnUnwatchedRunFailureWithNoPublisherIsOnlyLogged(t *testing.T) {
	t.Parallel()

	env := testEnv(t)
	c := &coordinator{sessions: env.sessions}
	require.NotPanics(t, func() { c.reportUnwatchedError(newTestSession(t, env).ID, errors.New("provider error")) })
}
