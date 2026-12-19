package agent

import (
	"context"
	"errors"
	"sync"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/hooks"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
)

// A deferred call records whether its hooks already ran, so its resume
// doesn't run them twice. Hooks run for another tool don't count.
func TestADeferredCallRecordsWhetherItsOwnHooksRan(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		err          error
		wantHooksRan bool
		wantContext  string
	}{
		"no hooks": {err: permission.ErrDeferred, wantHooksRan: true},
		"its hooks": {
			err:          &hookedDeferral{err: permission.ErrDeferred, toolName: "bash", context: "from hook"},
			wantHooksRan: true,
			wantContext:  "from hook",
		},
		"another tool's hooks": {
			err:          &hookedDeferral{err: permission.ErrDeferred, toolName: "edit", context: "from hook"},
			wantHooksRan: false,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			call := hookedDeferredCall(restart.DeferredCall{ToolCallID: "c", ToolName: "bash"}, tc.err)
			require.Equal(t, tc.wantHooksRan, call.HooksRan)
			require.Equal(t, tc.wantContext, call.HookContext)
		})
	}
}

func TestADeferralKeepsHookMetadataOnlyWhenHooksRanOrRetargeted(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		result   hooks.AggregateResult
		wantMeta bool
	}{
		"no hooks":   {},
		"a hook ran": {result: hooks.AggregateResult{HookCount: 1}, wantMeta: true},
		"retargeted": {result: hooks.AggregateResult{Retarget: true}, wantMeta: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := deferredAfterHooks(permission.ErrDeferred, fantasy.ToolCall{Name: "bash"}, tc.result)
			var deferral *hookedDeferral
			require.ErrorAs(t, err, &deferral)
			require.Equal(t, tc.wantMeta, deferral.metadata != "")
		})
	}
}

func TestAResumedCallAddsTheContextItsHooksGave(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		content     string
		hookContext string
		want        string
	}{
		"no hook context": {content: "out", want: "out"},
		"empty output":    {hookContext: "ctx", want: "ctx"},
		"both":            {content: "out", hookContext: "ctx", want: "out\nctx"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := withHookAdditions(fantasy.NewTextResponse(tc.content), restart.DeferredCall{HooksRan: true, HookContext: tc.hookContext})
			require.Equal(t, tc.want, resp.Content)
		})
	}
}

func TestAResumedCallThatFailsLeavesOutItsHookAdditions(t *testing.T) {
	t.Parallel()
	failing := fantasy.NewAgentTool("bash", "Test tool.",
		func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.ToolResponse{}, errors.New("boom")
		})
	result, again := runDeferredCall(t.Context(), failing, restart.DeferredCall{
		ToolCallID: "c", ToolName: "bash", Input: "{}", HooksRan: true, HookContext: "ctx", HookMetadata: `{"a":1}`,
	})
	require.Nil(t, again)
	require.Empty(t, result.ClientMetadata)
	require.EqualError(t, result.Result.(fantasy.ToolResultOutputContentError).Error, "boom")
}

// Calls to tools that can't run in parallel run one at a time, and a call
// to a tool the agent no longer has fails without stopping the rest.
func TestResumedCallsAllRunInOrderUnlessTheirToolRunsInParallel(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var order []string
	record := fantasy.NewAgentTool("record", "Test tool.",
		func(_ context.Context, _ struct{}, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, call.ID)
			return fantasy.NewTextResponse(call.ID), nil
		})
	a := turnAgent(testEnv(t), &recordingModel{}, "system", 100, record)

	results, again := a.runDeferredCalls(t.Context(), []restart.DeferredCall{
		{ToolCallID: "first", ToolName: "record", Input: "{}"},
		{ToolCallID: "gone", ToolName: "missing", Input: "{}"},
		{ToolCallID: "second", ToolName: "record", Input: "{}"},
	})
	require.Equal(t, []*restart.DeferredCall{nil, nil, nil}, again)
	require.Equal(t, []string{"first", "second"}, order)
	require.Equal(t, fantasy.ToolResultOutputContentText{Text: "second"}, results[2].Result)
	require.EqualError(t, results[1].Result.(fantasy.ToolResultOutputContentError).Error, "tool not found: missing")
}

// A resume writes the result of every call that ran, even when an earlier
// call is deferred again.
func TestAResumeWritesTheResultsAfterACallDeferredAgain(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess := newTestSession(t, env)
	stall := fantasy.NewAgentTool("stall", "Test tool.",
		func(context.Context, struct{}, fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.ToolResponse{}, permission.ErrDeferred
		})
	a := turnAgent(env, &recordingModel{}, "system", 100, stall, okTool("work"))
	assistant, err := env.messages.AppendToLeaf(t.Context(), sess.ID, message.CreateMessageParams{
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.ToolCall{ID: "first", Name: "stall", Input: "{}", Finished: true},
			message.ToolCall{ID: "second", Name: "work", Input: "{}", Finished: true},
		},
	})
	require.NoError(t, err)
	tr := &turn{a: a, call: SessionAgentCall{SessionID: sess.ID}, largeModel: a.largeModel.Get(), leaf: assistant.ID}

	_, _, err = tr.runDeferred(t.Context(), restart.Marker{
		SessionID: sess.ID, LeafMessageID: assistant.ID, AssistantMessageID: assistant.ID,
		DeferredCalls: []restart.DeferredCall{
			{ToolCallID: "first", ToolName: "stall", Input: "{}"},
			{ToolCallID: "second", ToolName: "work", Input: "{}"},
		},
	})
	require.ErrorIs(t, err, ErrRestarting)
	require.Equal(t, map[string][]string{"second": {"ok"}}, toolResultContents(t, env, sess.ID))
}
