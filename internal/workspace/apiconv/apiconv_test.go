package apiconv_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func TestConfigReportsWhichMCPServersHoldACredential(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Providers: csync.NewMap[string, config.ProviderConfig](),
		MCP: config.MCPs{
			"bare":    {Type: config.MCPType("http")},
			"env":     {Env: map[string]string{"TOKEN": "x"}},
			"headers": {Headers: map[string]string{"Authorization": "x"}},
			"secret":  {ClientSecret: "x"},
		},
	}

	got := map[string]bool{}
	for _, m := range apiconv.Config(cfg, 0, nil).MCP {
		got[m.Name] = m.HasCredential
	}

	require.Equal(t, map[string]bool{"bare": false, "env": true, "headers": true, "secret": true}, got)
}

func TestConfigReportsHowEachProviderIsSignedIn(t *testing.T) {
	t.Parallel()
	providers := csync.NewMap[string, config.ProviderConfig]()
	providers.Set("key", config.ProviderConfig{ID: "key", APIKey: "sk"})
	providers.Set("none", config.ProviderConfig{ID: "none"})
	providers.Set("oauth", config.ProviderConfig{ID: "oauth", OAuthToken: &oauth.Token{AccessToken: "t"}})

	type creds struct{ apiKeySet, signedIn, hasCredential bool }
	got := map[string]creds{}
	for _, p := range apiconv.Config(&config.Config{Providers: providers}, 0, nil).Providers {
		got[p.ID] = creds{p.APIKeySet, p.SignedIn, p.HasCredential}
	}

	require.Equal(t, map[string]creds{
		"key":   {apiKeySet: true, hasCredential: true},
		"none":  {},
		"oauth": {signedIn: true, hasCredential: true},
	}, got)
}

func TestConfigRoundTripKeepsModelListsAndOptions(t *testing.T) {
	t.Parallel()
	models := []catwalk.Model{{ID: "gpt", Name: "GPT", ContextWindow: 1000}}
	providers := csync.NewMap[string, config.ProviderConfig]()
	providers.Set("openai", config.ProviderConfig{ID: "openai", ChatGPTModels: models})
	cfg := &config.Config{
		Providers: providers,
		Options: &config.Options{
			Progress:       new(true),
			DisabledSkills: []string{"x"},
			TUI: &config.TUIOptions{
				CompactMode:   true,
				ExpandActions: true,
				Completions:   config.Completions{MaxDepth: new(3)},
			},
		},
	}

	wire := apiconv.Config(cfg, 0, nil)

	require.Len(t, wire.Providers, 1)
	require.Nil(t, wire.Providers[0].Models)
	require.Equal(t, []api.Model{{ID: "gpt", Name: "GPT", ContextWindow: 1000}}, wire.Providers[0].ChatGPTModels)
	require.Equal(t, new(true), wire.Options.Progress)
	require.Equal(t, []string{"x"}, wire.Options.DisabledSkills)
	require.True(t, wire.Options.TUI.CompactMode)
	require.True(t, wire.Options.TUI.ExpandActions)
	require.Equal(t, new(3), wire.Options.TUI.CompletionsMaxDepth)

	back := apiconv.FromConfig(wire)

	p, ok := back.Providers.Get("openai")
	require.True(t, ok)
	require.Nil(t, p.Models)
	require.Equal(t, models, p.ChatGPTModels)
	require.True(t, back.Options.TUI.CompactMode)
	require.True(t, back.Options.TUI.ExpandActions)
	require.Equal(t, new(true), back.Options.Progress)
}

func TestConfigWithoutOptionsSendsZeroOptions(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}

	require.Equal(t, api.ConfigOptions{}, apiconv.Config(cfg, 0, nil).Options)
}

func TestConfigWithoutTUIOptionsSendsZeroTUI(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Providers: csync.NewMap[string, config.ProviderConfig](),
		Options:   &config.Options{Progress: new(true)},
	}

	wire := apiconv.Config(cfg, 0, nil)

	require.Equal(t, new(true), wire.Options.Progress)
	require.Equal(t, api.ConfigTUI{}, wire.Options.TUI)
}

func TestFromConfigReadsTheTriageTimeInSeconds(t *testing.T) {
	t.Parallel()

	require.Equal(t, int64(5), apiconv.FromConfig(api.Config{LastPermissionTriage: 5000}).LastPermissionTriage)
}

func TestLSPStateNamesRoundTrip(t *testing.T) {
	t.Parallel()
	for _, s := range []lsp.ServerState{lsp.StateUnstarted, lsp.StateStarting, lsp.StateReady, lsp.StateError, lsp.StateStopped, lsp.StateDisabled} {
		require.Equal(t, s, apiconv.FromLSPStateName(apiconv.LSPStateName(s)))
	}
	require.Equal(t, "unknown", apiconv.LSPStateName(lsp.ServerState(99)))
	require.Equal(t, lsp.StateUnstarted, apiconv.FromLSPStateName("bogus"))
}

func TestAgentModelRoundTripDropsProviderOptions(t *testing.T) {
	t.Parallel()
	m := workspace.AgentModel{
		CatwalkCfg: catwalk.Model{ID: "gpt", ContextWindow: 1000},
		ModelCfg:   config.SelectedModel{Model: "gpt", Provider: "openai", ProviderOptions: map[string]any{"k": "v"}},
	}

	wire := apiconv.AgentModel(m)

	require.NotNil(t, wire)
	got := apiconv.FromAgentModel(wire)
	require.Equal(t, m.CatwalkCfg, got.CatwalkCfg)
	require.Equal(t, config.SelectedModel{Model: "gpt", Provider: "openai"}, got.ModelCfg)
}

func TestFromAgentModelOfNilIsZero(t *testing.T) {
	t.Parallel()

	require.Equal(t, workspace.AgentModel{}, apiconv.FromAgentModel(nil))
}

func TestLeadCarriesItsCurrentTool(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		tool, description string
		want              *api.LeadActivity
	}{
		"working on a tool":        {tool: "view", want: &api.LeadActivity{Tool: "view"}},
		"on a call that describes": {tool: "bash", description: "Build GUI binary", want: &api.LeadActivity{Tool: "bash", Description: "Build GUI binary"}},
		"idle":                     {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire := apiconv.Lead("chief", workspace.ChiefLead{CurrentTool: tc.tool, CurrentToolDescription: tc.description})

			require.Equal(t, tc.want, wire.CurrentActivity)
			back := apiconv.FromLead(wire)
			require.Equal(t, tc.tool, back.CurrentTool)
			require.Equal(t, tc.description, back.CurrentToolDescription)
		})
	}
}

func TestAWaitingLeadSaysWhatItWaitsOn(t *testing.T) {
	t.Parallel()
	row := workspace.ChiefLead{ChiefLead: session.ChiefLead{WaitingOn: "job: gh pr checks --watch"}, Display: session.LeadWaiting}

	wire := apiconv.Lead("chief", row)

	require.Equal(t, "waiting", wire.DisplayState)
	require.Equal(t, "job: gh pr checks --watch", wire.WaitingOn)
	require.Equal(t, row.WaitingOn, apiconv.FromLead(wire).WaitingOn)
}

func TestLeadResultIsItsLatestCallsReport(t *testing.T) {
	t.Parallel()
	wire := apiconv.Lead("chief", workspace.ChiefLead{ChiefLead: session.ChiefLead{
		LastCallResult: "- Subagent fix-1 (lead) failed:\n  go test failed:\n    exit 1",
	}})

	require.Equal(t, "go test failed:\n  exit 1", wire.Result)

	withID := apiconv.Lead("chief", workspace.ChiefLead{ChiefLead: session.ChiefLead{
		LastCallResult: "- Subagent fix-1 (lead) completed:\n  Done.\n\n  subagent_id: fix-1",
	}})
	require.Equal(t, "Done.", withID.Result, "the resume handle is for the chief, not the report")

	mention := apiconv.Lead("chief", workspace.ChiefLead{ChiefLead: session.ChiefLead{
		LastCallResult: "- Subagent fix-1 (lead) completed:\n  See\n\n  subagent_id: fix-1\n  then more",
	}})
	require.Equal(t, "See\n\nsubagent_id: fix-1\nthen more", mention.Result, "only a last line is the trailer")

	onlyID := apiconv.Lead("chief", workspace.ChiefLead{ChiefLead: session.ChiefLead{
		LastCallResult: "- Subagent fix-1 (lead) completed:\n\n\n  subagent_id: fix-1",
	}})
	require.Empty(t, onlyID.Result, "a report that is only the trailer is empty")

	handedOn := apiconv.Lead("chief", workspace.ChiefLead{ChiefLead: session.ChiefLead{
		LastCallResult: "- Subagent fix-1 (lead) completed:\n  Done.\n\n  <background_jobs>\n  Handed to you: 019 e2e (running, 3s)\n  </background_jobs>\n\n  subagent_id: fix-1",
	}})
	require.Equal(t, "Done.\n\nBackground jobs: handed on 019 e2e (running, 3s)", handedOn.Result, "the jobs block is for the chief's model")
}

func TestFromLeadIsRunningOnlyWhileWorking(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		state string
		want  bool
	}{
		"working": {state: string(session.LeadWorking), want: true},
		"other":   {state: "finished", want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, apiconv.FromLead(api.Lead{DisplayState: tc.state}).Running)
		})
	}
}

func TestQuestionCarriesTheChiefVerdictOnlyWhenThereIsOne(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		verdict session.ChiefVerdict
		want    *api.ChiefVerdict
	}{
		"answered": {verdict: session.ChiefVerdictAnswered, want: &api.ChiefVerdict{Verdict: "answered", Reason: "why"}},
		"none":     {verdict: session.ChiefVerdictNone},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := session.LeadQuestion{ID: 7, ChiefVerdict: tc.verdict}
			if tc.verdict != session.ChiefVerdictNone {
				q.ChiefReason = "why"
			}

			wire := apiconv.Question(q)

			require.Equal(t, tc.want, wire.Chief)
			require.Equal(t, q, apiconv.FromQuestion(wire))
		})
	}
}

func TestMetadataEntryRoundTrip(t *testing.T) {
	t.Parallel()
	p := message.CreateMessageParams{
		Role:        message.User,
		MessageType: message.MessageType("note"),
		Parts:       []message.ContentPart{message.TextContent{Text: "hi"}},
	}

	wire, err := apiconv.MetadataEntry("s1", p)
	require.NoError(t, err)
	require.Equal(t, "s1", wire.SessionID)

	got, err := apiconv.FromMetadataEntry(wire)
	require.NoError(t, err)
	require.Equal(t, p, got)
}

func TestFromMetadataEntryRejectsBadParts(t *testing.T) {
	t.Parallel()

	_, err := apiconv.FromMetadataEntry(api.MetadataEntry{Parts: json.RawMessage(`{`)})

	require.ErrorContains(t, err, "decode metadata parts")
}

func TestStoredSubagentCallSendsMillisAndReadsSeconds(t *testing.T) {
	t.Parallel()
	c := session.SubagentCall{ID: "c", CreatedAt: 2, FinishedAt: 3, NotifiedAt: 4}

	wire := apiconv.StoredSubagentCall(c)

	require.Equal(t, [3]int64{2000, 3000, 4000}, [3]int64{wire.CreatedAt, wire.FinishedAt, wire.NotifiedAt})
	require.Equal(t, c, apiconv.FromStoredSubagentCall(wire))
}

func TestUnixMillisKeepsTheZeroTime(t *testing.T) {
	t.Parallel()
	at := time.UnixMilli(1500)

	require.True(t, apiconv.FromUnixMillis(0).IsZero())
	require.Equal(t, int64(0), apiconv.UnixMillis(time.Time{}))
	require.True(t, at.Equal(apiconv.FromUnixMillis(apiconv.UnixMillis(at))))
}

func TestMCPAuthStageNamesRoundTrip(t *testing.T) {
	t.Parallel()
	for _, s := range []mcpauth.Stage{mcpauth.StageDiscovering, mcpauth.StageRegistering, mcpauth.StageAwaitingBrowser, mcpauth.StageExchanging, mcpauth.StagePersisting} {
		got, ok := apiconv.FromMCPAuthStage(apiconv.MCPAuthStage(s))
		require.True(t, ok)
		require.Equal(t, s, got)
	}
	_, ok := apiconv.FromMCPAuthStage("bogus")
	require.False(t, ok)
}

func TestSkillStatesRoundTrip(t *testing.T) {
	t.Parallel()
	in := []*skills.SkillState{
		{Name: "ok", Path: "/ok", State: skills.StateNormal},
		{Name: "bad", Path: "/bad", State: skills.StateError, Err: errors.New("boom")},
	}

	wire := apiconv.SkillStates(in)

	require.Equal(t, []api.SkillState{
		{Name: "ok", Path: "/ok", State: "normal"},
		{Name: "bad", Path: "/bad", State: "error", Error: "boom"},
	}, wire)
	back := apiconv.FromSkillStates(wire)
	require.Equal(t, skills.StateNormal, back[0].State)
	require.NoError(t, back[0].Err)
	require.Equal(t, skills.StateError, back[1].State)
	require.EqualError(t, back[1].Err, "boom")
}

func TestFromSkillStatesReadsAnUnknownStateAsAnError(t *testing.T) {
	t.Parallel()

	got := apiconv.FromSkillStates([]api.SkillState{{Name: "x", State: "future"}})

	require.Equal(t, skills.StateError, got[0].State)
}

func TestCommandsListsMCPPromptsWithoutCustomCommands(t *testing.T) {
	t.Parallel()

	got := apiconv.Commands(nil, []commands.MCPPrompt{{ID: "p", PromptID: "pid", ClientID: "c"}})

	require.Equal(t, []api.Command{{Kind: api.CommandMCPPrompt, ID: "p", PromptID: "pid", ClientID: "c"}}, got)
}

func TestCommandsRoundTrip(t *testing.T) {
	t.Parallel()

	args := []commands.Argument{{ID: "A", Title: "a", Description: "d", DefaultValue: "v", Required: true}}
	custom := []commands.CustomCommand{{
		ID: "project:fix", Name: "fix", Description: "Fix", ArgumentHint: "<what>", Skills: []string{"go"},
		Content: "Fix $A.", Arguments: args, Source: "project", DisplayName: "fix (project)", Location: "/p/COMMAND.md",
		Problems: []string{"broken"}, UserOnly: true, ChiefFollow: true, Interactive: true,
	}}
	prompts := []commands.MCPPrompt{{ID: "srv:p", Title: "P", Description: "pd", PromptID: "p", ClientID: "srv", Arguments: args}}

	gotCustom, gotPrompts := apiconv.FromCommands(apiconv.Commands(custom, prompts))

	require.Equal(t, custom, gotCustom)
	require.Equal(t, prompts, gotPrompts)
}

func TestFromCommandsDropsAnUnknownKind(t *testing.T) {
	t.Parallel()

	custom, prompts := apiconv.FromCommands([]api.Command{{Kind: "future", ID: "x"}})

	require.Nil(t, custom)
	require.Nil(t, prompts)
}

func TestTheRestartingReasonIsErrRestarting(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, apiconv.FromError(&api.Error{Reason: api.ReasonRestarting, Message: "m"}), workspace.ErrRestarting)
	require.Equal(t, api.ReasonRestarting, apiconv.Error(workspace.ErrRestarting).Reason)
}

func TestAPromptRefusedForARestartIsRestartingOverTheWire(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("submit: %w", agent.ErrRestarting)

	require.Equal(t, api.ReasonRestarting, apiconv.Error(refusal).Reason, "the client sends it again once the host is back")
}

func TestAWrongHostRefusalCarriesTheHoldersPIDOverTheWire(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("submit: %w", &agent.WrongHostError{PID: 4242})

	wire := apiconv.Error(refusal)
	require.Equal(t, api.ReasonWrongHost, wire.Reason)
	require.Equal(t, 4242, wire.PID)
	require.Equal(t, refusal.Error(), wire.Message)

	data, err := json.Marshal(wire)
	require.NoError(t, err)
	var decoded api.Error
	require.NoError(t, json.Unmarshal(data, &decoded))
	got := apiconv.FromError(&decoded)
	require.ErrorIs(t, got, agent.ErrWrongHost)
	var wrong *agent.WrongHostError
	require.ErrorAs(t, got, &wrong)
	require.Equal(t, 4242, wrong.PID)
	require.Equal(t, refusal.Error(), got.Error())
}

func TestAQuestionCarriesWhyItsWakeWasHeld(t *testing.T) {
	t.Parallel()
	q := session.LeadQuestion{
		ID: 7, State: session.QuestionOpen, CreatedAt: 100, UpdatedAt: 300,
		NotifiedAt: 0, WakeHeldAt: 200, WakeHeldReason: session.WakeHeldBudget,
	}

	wire := apiconv.Question(q)

	require.Equal(t, int64(200), wire.WakeHeldAt)
	require.Equal(t, "budget", wire.WakeHeldReason)
	require.Equal(t, q, apiconv.FromQuestion(wire), "a client sees the held question as the chief's process does")

	q.NotifiedAt = 250
	require.Equal(t, q, apiconv.FromQuestion(apiconv.Question(q)))
}

func TestALeadsActivitySurvivesTheWire(t *testing.T) {
	t.Parallel()
	// A closed lead's latest call is its close, at 30_000; its work ended
	// at 20_000.
	closed := func(by session.LeadCloser, asked, viewed int64) session.ChiefLead {
		return session.ChiefLead{
			LastCallState: session.SubagentCallCompleted, FinishedAt: 30_000,
			PrevCallState: session.SubagentCallCompleted, PrevCallFinishedAt: 20_000,
			ClosedAt: 30_000, ClosedBy: by, LastQuestionAt: asked, ViewedAt: viewed,
		}
	}
	tests := map[string]session.ChiefLead{
		"none":                    {},
		"finished":                {LastCallState: session.SubagentCallCompleted, FinishedAt: 20_000, ViewedAt: 20_500},
		"stopped":                 {LastCallState: session.SubagentCallCancelled, FinishedAt: 20_000},
		"asked after it finished": {LastCallState: session.SubagentCallCompleted, FinishedAt: 20_000, LastQuestionAt: 25_000, ViewedAt: 24_000},
		"asked before it ended":   {LastCallState: session.SubagentCallCompleted, FinishedAt: 20_000, LastQuestionAt: 15_000, ViewedAt: 16_000},
		"closed by the chief":     closed(session.LeadClosedByChief, 0, 0),
		"closed, seen in time":    closed(session.LeadClosedByChief, 0, 20_998),
		"closed, seen after":      closed(session.LeadClosedByChief, 0, 20_999),
		"closed after a question": closed(session.LeadClosedByChief, 25_000, 24_000),
		"closed, question seen":   closed(session.LeadClosedByChief, 25_000, 25_000),
		"closed by the user":      closed(session.LeadClosedByUser, 10_000, 0),
	}
	for name, lead := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire := apiconv.Lead("chief", workspace.ChiefLead{ChiefLead: lead})
			got := apiconv.FromLead(wire)
			require.Equal(t, lead.Unseen(), got.Unseen())
			require.Equal(t, lead.LastActivityAt(), got.LastActivityAt())
			require.Equal(t, lead.ClosedBy, got.ClosedBy)
		})
	}
}

func TestLinksIsNilUntilOptionsLinksIsSet(t *testing.T) {
	t.Parallel()

	require.Nil(t, apiconv.Links(nil))
	require.Nil(t, apiconv.Links(&config.Config{}))
	require.Nil(t, apiconv.Links(&config.Config{Options: &config.Options{}}))
	links := &config.LinksOptions{GitHubOwners: []string{"tally"}, LinearWorkspace: "https://linear.app/tally", LinearTeams: []string{"QA"}}
	require.Equal(t,
		&api.Links{GitHubOwners: []string{"tally"}, LinearWorkspace: "https://linear.app/tally", LinearTeams: []string{"QA"}},
		apiconv.Links(&config.Config{Options: &config.Options{Links: links}}))
}

func TestWhatALeadWasAskedSurvivesTheWire(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		asked *session.LeadAsked
		want  *api.LeadAsked
	}{
		"inherited answer": {
			asked: &session.LeadAsked{
				Kind: session.LeadAskedAnswer, Text: "Yes", Question: "Point ferry at v0.1.1?", At: 1_700_000_000_000,
				ChiefMessageID: "msg-7", Via: "tidepool-sync",
			},
			want: &api.LeadAsked{
				Kind: "answer", Text: "Yes", Question: "Point ferry at v0.1.1?", At: 1_700_000_000_000,
				ChiefMessageID: "msg-7", Via: "tidepool-sync",
			},
		},
		"none": {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire := apiconv.Lead("chief", workspace.ChiefLead{ChiefLead: session.ChiefLead{Asked: tc.asked}})

			require.Equal(t, tc.want, wire.Asked)
			require.Equal(t, tc.asked, apiconv.FromLead(wire).Asked)
			encoded, err := json.Marshal(wire)
			require.NoError(t, err)
			if tc.want == nil {
				require.NotContains(t, string(encoded), `"asked"`)
				return
			}
			require.Contains(t, string(encoded), `"asked":{"kind":"answer","text":"Yes","question":"Point ferry at v0.1.1?","at":1700000000000,"chief_message_id":"msg-7","via":"tidepool-sync"}`)
		})
	}
}

func TestAQueuedInputKeepsItsMarksOverTheWire(t *testing.T) {
	t.Parallel()
	tests := map[string]agent.QueuedInput{
		"a forward":   {Text: "About tally-lint: also the docs", Forwarded: true},
		"untyped":     {Text: "Review ferry", Untyped: true},
		"typed as is": {Text: "About tally-lint: also the docs"},
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire := apiconv.QueuedInput(in)
			require.Equal(t, in.Forwarded, wire.Forwarded)
			require.Equal(t, in.Untyped, wire.Untyped)
			raw, err := json.Marshal(wire)
			require.NoError(t, err)
			var back api.QueuedInput
			require.NoError(t, json.Unmarshal(raw, &back))

			require.Equal(t, in, apiconv.FromQueuedInput(back))
		})
	}
}
