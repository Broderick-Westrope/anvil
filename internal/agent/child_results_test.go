package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

const childResultMarker = "Background subagent results:"

// finishedBackgroundCall stores a background call of parentID that ended
// with result, and returns its ID.
func finishedBackgroundCall(t *testing.T, env fakeEnv, parentID, id, result string) string {
	t.Helper()
	ctx := t.Context()
	child, err := env.sessions.CreateTaskSession(ctx, id, parentID, "child")
	require.NoError(t, err)
	_, err = env.sessions.CreateSubagent(ctx, session.Subagent{
		SessionID: child.ID, ParentSessionID: parentID, Origin: session.SubagentOriginTask, AgentType: "fixer", Depth: 2,
	})
	require.NoError(t, err)
	require.NoError(t, env.sessions.CreateSubagentCall(ctx, session.SubagentCall{
		ID: id, SessionID: child.ID, Kind: session.SubagentCallNew, Background: true,
		State: session.SubagentCallRunning, InstanceID: "inst", Pid: 1,
	}))
	won, err := env.sessions.EndBackgroundSubagentCall(ctx, id, "inst", session.SubagentCallCompleted, result)
	require.NoError(t, err)
	require.True(t, won)
	return id
}

func childResultNotices(prompt []fantasy.Message) []string {
	var out []string
	for _, msg := range prompt {
		if text := textOf(msg); msg.Role == fantasy.MessageRoleUser && strings.Contains(text, childResultMarker) {
			out = append(out, text)
		}
	}
	return out
}

func TestChildResultIsDeliveredAtTheNextStepOnce(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	callID := finishedBackgroundCall(t, env, sess.ID, "msg-1$$call-1", "- Subagent fixer-1 completed:\n  all done")

	tool := stepTool("work", func(_ context.Context, call int) fantasy.ToolResponse {
		if call == 0 {
			store.AddChildResult(jobevents.ChildResult{CallID: callID, SessionID: sess.ID, Text: "- Subagent fixer-1 completed:\n  all done", Wakes: true})
		}
		return fantasy.NewTextResponse("ok")
	})
	model := &scriptedModel{toolName: "work", toolSteps: 2}
	require.NoError(t, runJobEventsSession(t, jobEventsAgent(env, env.messages, model, store, tool), sess.ID))

	require.Empty(t, childResultNotices(model.prompts[0]))
	got := childResultNotices(model.prompts[1])
	require.Len(t, got, 1)
	require.Contains(t, got[0], "all done")
	require.Len(t, childResultNotices(model.prompts[2]), 1, "the delivered notice stays in history, not repeated")

	call, err := env.sessions.GetSubagentCall(t.Context(), callID)
	require.NoError(t, err)
	require.NotZero(t, call.NotifiedAt)
	require.False(t, store.HasChildResult(callID))
}

func TestChildResultAnotherProcessDeliveredIsDropped(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	callID := finishedBackgroundCall(t, env, sess.ID, "msg-1$$call-1", "result")
	tx, err := env.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = env.sessions.ClaimSubagentNotices(t.Context(), tx, []string{callID}, time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	store.AddChildResult(jobevents.ChildResult{CallID: callID, SessionID: sess.ID, Text: "result", Wakes: true})
	model := &scriptedModel{toolName: "work", toolSteps: 0}
	require.NoError(t, runJobEventsSession(t, jobEventsAgent(env, env.messages, model, store), sess.ID))

	require.Empty(t, childResultNotices(model.prompts[0]))
	require.False(t, store.HasChildResult(callID))
}
