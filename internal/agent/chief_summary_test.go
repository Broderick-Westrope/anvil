package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func summaryReply(int) ([]fantasy.StreamPart, error) {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
		{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "## Thread\nNaming things."},
		{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
		{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop},
	}, nil
}

func chiefConversation(t *testing.T, env fakeEnv, sessionID string, exchanges int) []string {
	t.Helper()
	var ids []string
	parent := ""
	for i := range exchanges {
		for _, role := range []message.MessageRole{message.User, message.Assistant} {
			msg, err := env.messages.Create(t.Context(), sessionID, message.CreateMessageParams{
				Role:            role,
				Parts:           []message.ContentPart{message.TextContent{Text: strings.Repeat("x", 40) + string(rune('a'+i))}, message.Finish{Reason: message.FinishReasonEndTurn}},
				ParentMessageID: parent,
			})
			require.NoError(t, err)
			parent = msg.ID
			ids = append(ids, msg.ID)
		}
	}
	return ids
}

func markedMessages(msgs []fantasy.Message) []int {
	var marked []int
	for i, msg := range msgs {
		if len(msg.ProviderOptions) > 0 {
			marked = append(marked, i)
		}
	}
	return marked
}

func TestTheChiefsSummaryIsAskedForInItsTurnsShape(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		sinceTurn    time.Duration
		changePrefix bool
		wantMarkers  bool
	}{
		"right after a turn the cache is warm, so it's marked to be read": {sinceTurn: time.Minute, wantMarkers: true},
		"once the cache has expired it sends no markers":                  {sinceTurn: 2 * time.Hour},
		"a cache about to expire counts as gone":                          {sinceTurn: 4*time.Minute + 30*time.Second},
		"a cache from before a restart is never this process's":           {},
		"a turn on another prefix left nothing to read":                   {sinceTurn: time.Minute, changePrefix: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			model := &recordingModel{respond: summaryReply}
			m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
			a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
			a.chiefSummary = true
			a.tools.SetSlice([]fantasy.AgentTool{fantasy.NewAgentTool("lead_list", "List leads.",
				func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					return fantasy.NewTextResponse("leads"), nil
				})})
			sess := newTestSession(t, env)
			ids := chiefConversation(t, env, sess.ID, 5)
			if tt.sinceTurn > 0 {
				turn := a.cacheWriteNow(m)
				turn.at = time.Now().Add(-tt.sinceTurn)
				a.lastCacheWrite.Set(sess.ID, turn)
			}
			if tt.changePrefix {
				a.SetSystemPrompt("system, changed since the turn")
			}

			require.NoError(t, a.Summarize(t.Context(), sess.ID, nil))

			calls := model.recorded()
			require.Len(t, calls, 1)
			call := calls[0]
			require.Equal(t, []string{a.systemPrompt.Get()}, systemTexts(call.Prompt))
			require.NotContains(t, call.Headers, hourCacheHeader, "a five-minute cache asks for no TTL")
			last := call.Prompt[len(call.Prompt)-1]
			require.Equal(t, fantasy.MessageRoleUser, last.Role)
			require.Contains(t, textOf(last), "<compaction_request>")
			if tt.wantMarkers {
				require.Equal(t, []int{0, len(call.Prompt) - 2, len(call.Prompt) - 1}, markedMessages(call.Prompt))
				require.Len(t, call.Tools, 1, "the tools are part of the cached prefix")
			} else {
				require.Empty(t, markedMessages(call.Prompt))
				require.Empty(t, call.Tools, "with nothing cached the tools only cost and tempt")
			}

			msgs, err := env.messages.List(t.Context(), sess.ID)
			require.NoError(t, err)
			idx := slices.IndexFunc(msgs, func(m message.Message) bool { return m.MessageType == message.MessageTypeCompaction })
			require.GreaterOrEqual(t, idx, 0)
			var compaction message.CompactionContent
			for _, part := range msgs[idx].Parts {
				if cc, ok := part.(message.CompactionContent); ok {
					compaction = cc
				}
			}
			require.Equal(t, ids[4], compaction.FirstKeptEntryID, "the last 3 exchanges stay verbatim")
			require.Greater(t, compaction.TokensBefore, compaction.TokensAfter)
			require.Greater(t, compaction.TokensAfter, (a.RequestOverhead()+3)/4, "the size after counts the system prompt and tools")
		})
	}
}

func TestOtherSessionsKeepTheGenericSummary(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	model := &recordingModel{respond: summaryReply}
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	sessionID, _ := sessionWithUserMessage(t, env)

	require.NoError(t, a.Summarize(t.Context(), sessionID, nil))

	call := model.recorded()[0]
	require.Equal(t, []string{string(summaryPrompt)}, systemTexts(call.Prompt))
	require.Empty(t, call.Tools)
}

func leadListCallReply(int) ([]fantasy.StreamPart, error) {
	return []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
		{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "Let me check lead_list first."},
		{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
		{Type: fantasy.StreamPartTypeToolInputStart, ID: "call_1", ToolCallName: "lead_list"},
		{Type: fantasy.StreamPartTypeToolInputEnd, ID: "call_1"},
		{Type: fantasy.StreamPartTypeToolCall, ID: "call_1", ToolCallName: "lead_list", ToolCallInput: "{}"},
		{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonToolCalls},
	}, nil
}

func TestAWarmChiefSummaryThatCallsAToolIsAskedAgainWithoutTools(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		retry   func(int) ([]fantasy.StreamPart, error)
		wantErr error
	}{
		"the retry writes the summary":          {retry: summaryReply},
		"a retry that still calls a tool fails": {retry: leadListCallReply, wantErr: errEmptySummary},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			model := &recordingModel{respond: func(n int) ([]fantasy.StreamPart, error) {
				if n == 0 {
					return leadListCallReply(n)
				}
				return tt.retry(n)
			}}
			m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
			a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
			a.chiefSummary = true
			a.tools.SetSlice([]fantasy.AgentTool{fantasy.NewAgentTool("lead_list", "List leads.",
				func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
					return fantasy.NewTextResponse("leads"), nil
				})})
			sess := newTestSession(t, env)
			ids := chiefConversation(t, env, sess.ID, 2)
			a.lastCacheWrite.Set(sess.ID, a.cacheWriteNow(m))

			err := a.Summarize(t.Context(), sess.ID, nil)

			calls := model.recorded()
			require.Len(t, calls, 2)
			require.Len(t, calls[0].Tools, 1)
			require.Empty(t, calls[1].Tools)
			require.Empty(t, markedMessages(calls[1].Prompt))
			msgs, listErr := env.messages.List(t.Context(), sess.ID)
			require.NoError(t, listErr)
			compacted := slices.ContainsFunc(msgs, func(m message.Message) bool { return m.MessageType == message.MessageTypeCompaction })
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				require.False(t, compacted)
				got, getErr := env.sessions.Get(t.Context(), sess.ID)
				require.NoError(t, getErr)
				require.Equal(t, ids[len(ids)-1], got.LeafMessageID)
				return
			}
			require.NoError(t, err)
			require.True(t, compacted)
			for _, msg := range msgs {
				for _, part := range msg.Parts {
					if cc, ok := part.(message.CompactionContent); ok {
						require.NotContains(t, cc.Summary, "Let me check")
					}
				}
			}
		})
	}
}

func TestTheChiefsTailStopsAtAnEarlierCompaction(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	model := &recordingModel{respond: summaryReply}
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	a.chiefSummary = true
	sess := newTestSession(t, env)
	ids := chiefConversation(t, env, sess.ID, 5)
	earlier, err := env.messages.Create(t.Context(), sess.ID, message.CreateMessageParams{
		Role: message.Assistant, MessageType: message.MessageTypeCompaction, ParentMessageID: ids[9],
		Parts: []message.ContentPart{message.CompactionContent{Summary: "earlier", FirstKeptEntryID: ids[8]}, message.Finish{Reason: message.FinishReasonEndTurn}},
	})
	require.NoError(t, err)
	parent := earlier.ID
	for _, role := range []message.MessageRole{message.User, message.Assistant} {
		msg, err := env.messages.Create(t.Context(), sess.ID, message.CreateMessageParams{
			Role: role, ParentMessageID: parent,
			Parts: []message.ContentPart{message.TextContent{Text: "after"}, message.Finish{Reason: message.FinishReasonEndTurn}},
		})
		require.NoError(t, err)
		parent = msg.ID
	}

	require.NoError(t, a.Summarize(t.Context(), sess.ID, nil))

	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	var latest message.CompactionContent
	for _, msg := range msgs {
		for _, part := range msg.Parts {
			if cc, ok := part.(message.CompactionContent); ok && cc.Summary != "earlier" {
				latest = cc
			}
		}
	}
	require.Equal(t, ids[8], latest.FirstKeptEntryID, "messages the earlier compaction summarised stay summarised")
}

func TestAnIdleCompactionThatFailsLeavesNoTrace(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	overloaded := &fantasy.ProviderError{Title: "bad request", Message: "nope", StatusCode: 400}
	model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) { return nil, overloaded }}
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	a.chiefSummary = true
	sess := newTestSession(t, env)
	ids := chiefConversation(t, env, sess.ID, 2)

	_, err := a.admission.submit(t.Context(), sess.ID, submission{exclusive: true, yields: true, run: func(ctx context.Context) (*fantasy.AgentResult, error) {
		return nil, a.summarizeOwned(ctx, sess.ID, nil)
	}})
	require.ErrorIs(t, err, overloaded)

	got, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	require.Equal(t, ids[len(ids)-1], got.LeafMessageID)
	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	require.False(t, slices.ContainsFunc(msgs, func(m message.Message) bool { return m.MessageType == message.MessageTypeCompaction }))
}

func TestTheChiefsCompactionCountsWhatItKeeps(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		exchanges int
		keptFrom  int
	}{
		"a short conversation is kept whole": {exchanges: 2, keptFrom: 0},
		"a long one keeps its last three":    {exchanges: 5, keptFrom: 4},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			model := &recordingModel{respond: summaryReply}
			m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
			a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
			a.chiefSummary = true
			sess := newTestSession(t, env)
			ids := chiefConversation(t, env, sess.ID, tt.exchanges)

			require.NoError(t, a.Summarize(t.Context(), sess.ID, nil))

			msgs, err := env.messages.List(t.Context(), sess.ID)
			require.NoError(t, err)
			byID := make(map[string]message.Message)
			var compaction message.CompactionContent
			for _, msg := range msgs {
				byID[msg.ID] = msg
				for _, part := range msg.Parts {
					if cc, ok := part.(message.CompactionContent); ok {
						compaction = cc
					}
				}
			}
			require.Equal(t, ids[tt.keptFrom], compaction.FirstKeptEntryID)
			var kept []message.Message
			for _, id := range ids[tt.keptFrom:] {
				kept = append(kept, byID[id])
			}
			want := (a.RequestOverhead() + 3) / 4
			for _, msg := range message.FilterBranchPathForContext(kept) {
				want += message.EstimateMessageTokens(msg)
			}
			want += message.EstimateMessageTokens(message.Message{Parts: []message.ContentPart{message.TextContent{Text: compaction.Summary}}})
			require.Equal(t, want, compaction.TokensAfter)
		})
	}
}

func TestAColdSummaryThatCallsAToolFailsWithoutAskingAgain(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	model := &recordingModel{respond: leadListCallReply}
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	a.chiefSummary = true
	sess := newTestSession(t, env)
	chiefConversation(t, env, sess.ID, 2)

	err := a.Summarize(t.Context(), sess.ID, nil)

	require.ErrorIs(t, err, errEmptySummary)
	require.Len(t, model.recorded(), 1)
}

func TestTheChiefsSummarySeesHisTodayList(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	model := &recordingModel{respond: summaryReply}
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	a.chiefSummary = true
	sess := newTestSession(t, env)
	chiefConversation(t, env, sess.ID, 2)
	sess, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	sess.Todos = []session.Todo{{Content: "Name the ferry release", Status: session.TodoStatusInProgress, ActiveForm: "Ask for names"}, {Content: "Ship tally#9", Status: session.TodoStatusCompleted, ActiveForm: "Merged"}}
	_, err = env.sessions.Save(t.Context(), sess)
	require.NoError(t, err)

	require.NoError(t, a.Summarize(t.Context(), sess.ID, nil))

	call := model.recorded()[0]
	request := textOf(call.Prompt[len(call.Prompt)-1])
	require.Contains(t, request, "## His Today list")
	require.Contains(t, request, "Name the ferry release")
	compacted, err := env.sessions.Get(t.Context(), sess.ID)
	require.NoError(t, err)
	msgs, err := env.messages.List(t.Context(), sess.ID)
	require.NoError(t, err)
	var summary string
	for _, m := range msgs {
		if m.ID == compacted.LeafMessageID {
			for _, part := range m.Parts {
				if c, ok := part.(message.CompactionContent); ok {
					summary = c.Summary
				}
			}
		}
	}
	require.True(t, strings.HasPrefix(summary, "## Thread\nNaming things."), "the model's summary comes first")
	require.Contains(t, summary, "## His Today list (your todos)\n\n- [in_progress] Name the ferry release (next: Ask for names)\n- [completed] Ship tally#9", "the chief reads Today again after compacting")
	require.NotContains(t, summary, "(next: Merged)")
}

type anthropicRecordingModel struct{ *recordingModel }

func (anthropicRecordingModel) Provider() string { return anthropic.Name }

func TestAChiefOnTheHourCacheSummarisesWarmHalfAnHourAfterATurn(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	model := &recordingModel{respond: summaryReply}
	m := Model{
		Model:      anthropicRecordingModel{model},
		ModelCfg:   config.SelectedModel{Provider: string(catwalk.InferenceProviderAnthropic)},
		CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000, CostPer1MIn: 4, CostPer1MInCached: 5},
	}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	a.chiefSummary = true
	a.hourCache = &hourCache{}
	sess := newTestSession(t, env)
	_, err := a.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "hello"})
	require.NoError(t, err)
	a.now = func() time.Time { return time.Now().Add(30 * time.Minute) }

	require.NoError(t, a.Summarize(t.Context(), sess.ID, nil))

	calls := model.recorded()
	idx := slices.IndexFunc(calls, func(call fantasy.Call) bool {
		return len(call.Prompt) > 0 && strings.Contains(textOf(call.Prompt[len(call.Prompt)-1]), "<compaction_request>")
	})
	require.GreaterOrEqual(t, idx, 0, "the run's title call can land after the summary, so find the summary by its request")
	summary := calls[idx]
	require.Equal(t, hourCacheTTL, summary.Headers[hourCacheHeader])
	require.NotEmpty(t, markedMessages(summary.Prompt))
}
