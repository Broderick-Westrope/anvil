package agent

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// Adoption leaves a call its restart resumes and still adopts the orphaned
// calls after it.
func TestAdoptionInterruptsTheOrphansAfterACallAwaitingItsResume(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	restarts := restart.NewStore(db.New(env.conn))
	self := jobstore.Runner{InstanceID: testInstanceID, PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	WithRestarts(restarts, self)(c)
	awaiting, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-1", testInstanceID, os.Getpid())
	orphan, _ := backgroundRow(t, env, parent.ID, "msg-1$$call-2", testInstanceID, os.Getpid())
	require.NoError(t, restarts.SaveMarker(t.Context(), restart.Marker{Owner: self, SessionID: awaiting, CallID: awaiting}))

	c.AdoptBackgroundCalls(t.Context())

	call, err := env.sessions.GetSubagentCall(t.Context(), awaiting)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallRunning, call.State)
	call, err = env.sessions.GetSubagentCall(t.Context(), orphan)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallInterrupted, call.State)
	results, _, _ := store.ClaimNotices(parent.ID, 5, nil)
	require.Len(t, results, 1)
	require.Equal(t, orphan, results[0].CallID)
}

func TestARestartedCallsResultKeepsOnlyTheRepliesSinceItStarted(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env)
	sess := newTestSession(t, env)
	reply := func(text string, parts ...message.ContentPart) message.Message {
		msg, err := env.messages.AppendToLeaf(t.Context(), sess.ID, message.CreateMessageParams{
			Role: message.Assistant, Parts: append([]message.ContentPart{message.TextContent{Text: text}}, parts...),
		})
		require.NoError(t, err)
		return msg
	}
	before := reply("before the call")
	_, err := env.conn.ExecContext(t.Context(), "UPDATE messages SET created_at = 1 WHERE id = ?", before.ID)
	require.NoError(t, err)
	_, err = env.messages.AppendToLeaf(t.Context(), sess.ID, message.CreateMessageParams{
		Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "a user message"}},
	})
	require.NoError(t, err)
	// A reply in the same instant the call started counts as since it.
	atStart := reply("as the call started")
	_, err = env.conn.ExecContext(t.Context(), "UPDATE messages SET created_at = 2 WHERE id = ?", atStart.ID)
	require.NoError(t, err)
	reply("calling a tool", message.ToolCall{ID: "c", Name: "view", Input: "{}", Finished: true})
	reply("since the call")

	replies, err := c.repliesSince(t.Context(), sess.ID, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"as the call started", "since the call"}, replies)
}
