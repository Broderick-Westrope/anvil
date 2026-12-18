package apiserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestAChangedQuestionIsPublishedPastOneThatCantBeRead(t *testing.T) {
	h := startChief(t)
	_, leadID := chiefWithLead(t, h)
	q, err := h.f.Sessions.CreateQuestion(h.f.Context, leadID, "Which branch?", time.Now())
	require.NoError(t, err)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })

	apiserver.PokeQuestion(h.s, -1)
	apiserver.PokeQuestion(h.s, q.ID)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventLeadQuestionChanged })
	ev := got[len(got)-1]
	require.Equal(t, fmt.Sprintf("question:%d", q.ID), ev.Key)
	var wire api.Question
	require.NoError(t, json.Unmarshal(ev.Data, &wire))
	require.Equal(t, "Which branch?", wire.Body)
}

func TestALeadThatVanishesIsPublishedClosed(t *testing.T) {
	h := startChief(t)
	chiefID, leadID := chiefWithLead(t, h)
	kept, err := h.f.Sessions.CreateTaskSession(h.f.Context, "msg-2$$call-2", chiefID, "Keep going")
	require.NoError(t, err)
	_, err = h.f.Sessions.CreateLeadSubagent(h.f.Context, session.Subagent{
		SessionID: kept.ID, ParentSessionID: chiefID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chiefID}, session.SubagentCall{ID: kept.ID + "-start", SessionID: kept.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	events := stream(t, h.client("gui"), []string{api.ScopeGlobal}, "")
	h.s.Poke()
	seen := map[string]bool{}
	until(t, events, func(ev api.Event) bool {
		var l api.Lead
		if ev.Type == api.EventLeadChanged && json.Unmarshal(ev.Data, &l) == nil {
			seen[l.SessionID] = true
		}
		return seen[leadID] && seen[kept.ID]
	})

	_, err = h.f.Conn.ExecContext(h.f.Context, "DELETE FROM leads WHERE session_id = ?", leadID)
	require.NoError(t, err)
	h.s.Poke()

	until(t, events, func(ev api.Event) bool {
		var l api.Lead
		return ev.Type == api.EventLeadChanged && json.Unmarshal(ev.Data, &l) == nil && l.SessionID == leadID && l.DisplayState == "closed"
	})
}

func TestAJobsLastOutputIsPublishedToTheTenSeconds(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("tui"))
	bs, err := shell.GetBackgroundShellManager().Start(h.f.Context, t.TempDir(), nil, "echo hi; sleep 30", "a talker")
	require.NoError(t, err)
	t.Cleanup(func() { _ = shell.GetBackgroundShellManager().Kill(bs.ID()) })
	id, err := shell.GetBackgroundShellManager().Publish(h.f.Context, bs.ID(), shell.PublishOptions{SessionID: sess.ID})
	require.NoError(t, err)

	var job api.Job
	require.Eventually(t, func() bool {
		h.s.Poke()
		for _, j := range snapshotOf(t, h, api.ScopeProject).Jobs {
			if j.ID == id && !j.LastOutputAt.IsZero() {
				job = j
				return true
			}
		}
		return false
	}, 10*time.Second, 100*time.Millisecond)

	require.Equal(t, job.LastOutputAt.Truncate(10*time.Second), job.LastOutputAt, "output times are coarse so a chatty job doesn't flood the journal")
}

// startJob starts a background job, which nothing announces, so only a
// derived publish reports it.
func startJob(t *testing.T, h *harness) string {
	t.Helper()
	bs, err := shell.GetBackgroundShellManager().Start(h.f.Context, t.TempDir(), nil, "sleep 30", "a sleeper")
	require.NoError(t, err)
	t.Cleanup(func() { _ = shell.GetBackgroundShellManager().Kill(bs.ID()) })
	id, err := shell.GetBackgroundShellManager().Publish(h.f.Context, bs.ID(), shell.PublishOptions{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = shell.GetBackgroundShellManager().Kill(id) })
	return id
}

func jobPublished(t *testing.T, events <-chan api.Event, id string) time.Time {
	t.Helper()
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventJobChanged && ev.Key == "job:"+id })
	return time.Now()
}

func TestThePublisherSettlesAndSpacesItsPublishes(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("w"), []string{api.ScopeProject}, "")
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })
	quiet := 400 * time.Millisecond
	time.Sleep(quiet)

	first := time.Now()
	a := startJob(t, h)
	h.s.Poke()
	require.GreaterOrEqual(t, jobPublished(t, events, a).Sub(first), 20*time.Millisecond,
		"a poke waits for the changes behind it to settle")

	b := startJob(t, h)
	h.s.Poke()
	require.GreaterOrEqual(t, jobPublished(t, events, b).Sub(first), 250*time.Millisecond,
		"publishes are at least a quarter second apart")

	time.Sleep(quiet)
	c := startJob(t, h)
	poked := time.Now()
	h.s.Poke()
	require.Less(t, jobPublished(t, events, c).Sub(poked), quiet, "a poke long after the last publish waits only to settle")
}

// localRunningChild runs a subagent from the server's own workspace, so no
// attached window's calls poke the publisher.
func localRunningChild(t *testing.T, h *harness) (child, parent string) {
	t.Helper()
	sess, err := h.f.Workspace.CreateSession(t.Context(), "parent")
	require.NoError(t, err)
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.f.Provider.Enqueue(
		branchfixture.Response{ToolName: "task", ToolInput: `{"subagent_type":"reviewer","prompt":"go","description":"go"}`},
		branchfixture.Response{Text: "child", Started: started, Release: release},
		branchfixtureText("parent done"),
	)
	go func() {
		_ = h.f.Workspace.AgentRun(context.Background(), sess.ID, "delegate", agent.QueuedInput{Text: "delegate"})
	}()
	<-started
	require.NoError(t, h.f.Conn.QueryRowContext(t.Context(), "SELECT id FROM sessions WHERE parent_session_id = ?", sess.ID).Scan(&child))
	return child, sess.ID
}

func TestARunningCallKeepsThePublisherSweeping(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithAgents("reviewer")))
	child, parent := localRunningChild(t, h)
	steer(t, h, "gui", child, "look at main")
	events := stream(t, h.client("w"), []string{api.SessionScope(parent), api.ScopeProject}, "")
	h.s.Poke()
	until(t, events, func(ev api.Event) bool {
		var c api.SubagentCallChanged
		return ev.Type == api.EventSubagentCallChanged && json.Unmarshal(ev.Data, &c) == nil &&
			c.SessionID == child && len(c.PendingSteers) == 1 && c.PendingSteers[0].Text == "look at main"
	})

	id := startJob(t, h)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventJobChanged && ev.Key == "job:"+id })
	for _, ev := range got {
		require.NotEqual(t, api.EventSubagentCallChanged, ev.Type, "an unchanged call isn't published again")
	}
}

func TestWithoutRunningCallsThePublisherWaitsForAPoke(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("w"), []string{api.ScopeProject}, "")
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })
	const activeSweep = time.Second
	id := startJob(t, h)

	select {
	case ev := <-events:
		require.NotEqual(t, api.EventJobChanged, ev.Type, "nothing is running, so the job waits for the half-minute sweep or a poke")
	case <-time.After(2 * activeSweep):
	}
	h.s.Poke()
	jobPublished(t, events, id)
}

func TestCommandsThatCantBeReadArePublishedOnceTheyCan(t *testing.T) {
	h := start(t, false)
	events := stream(t, h.client("gui"), []string{api.ScopeProject}, "")
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })
	var mu sync.Mutex
	readErr := errors.New("disk gone")
	apiserver.ReadCommandsWith(h.s, func() ([]api.Command, error) {
		mu.Lock()
		defer mu.Unlock()
		if readErr != nil {
			return nil, readErr
		}
		return []api.Command{{Kind: api.CommandCustom, ID: "ship"}}, nil
	})

	require.NoError(t, apiserver.PublishCommands(t.Context(), h.s))
	mu.Lock()
	readErr = nil
	mu.Unlock()
	require.NoError(t, apiserver.Flush(t.Context(), h.s))

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventCommandsChanged })
	var cmds []api.Command
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &cmds))
	require.Equal(t, "ship", cmds[0].ID)
}
