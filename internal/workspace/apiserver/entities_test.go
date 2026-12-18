package apiserver_test

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

func TestJobsArePublishedAndReadByTheAttachedWindow(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("tui"))
	w := attach(t, h)
	go func() { _ = w.Stream(t.Context(), func(tea.Msg) {}) }()

	bs, err := shell.GetBackgroundShellManager().Start(h.f.Context, t.TempDir(), nil, "sleep 30", "a sleeper")
	require.NoError(t, err)
	t.Cleanup(func() { _ = shell.GetBackgroundShellManager().Kill(bs.ID()) })
	child, err := h.f.Sessions.CreateTaskSession(h.f.Context, "m1$$c1", sess.ID, "a subagent")
	require.NoError(t, err)
	id, err := shell.GetBackgroundShellManager().Publish(h.f.Context, bs.ID(), shell.PublishOptions{SessionID: child.ID})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		for _, j := range w.RunningJobs() {
			if j.ID == id {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)
	require.NotEmpty(t, w.ListSessionJobs(sess.ID), "a subagent's job is in its parent's tree")

	require.NoError(t, shell.GetBackgroundShellManager().Kill(id))
	h.s.Poke()
	require.Eventually(t, func() bool { return len(w.ListSessionJobs(sess.ID)) == 0 }, 35*time.Second, 50*time.Millisecond, "a removed job is published removed")
}

func TestReturnedSteersAckIsEmptyWithNothingReturned(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)

	require.Empty(t, w.AgentTakeReturnedSteers("root"))
}

func TestReloadPreviewListsQueuesAndJobs(t *testing.T) {
	h := start(t, false)
	var preview api.ReloadPreview
	_, err := h.client("tui").Call(t.Context(), "instance.reload_preview", nil, &preview)
	require.NoError(t, err)
	require.Empty(t, preview.QueuedBySession)
}

func TestTheAttachedWindowReadsTheInstance(t *testing.T) {
	h := start(t, false)
	w := attach(t, h)
	go func() { _ = w.Stream(t.Context(), func(tea.Msg) {}) }()

	require.Eventually(t, func() bool { return w.AgentModel().ModelCfg.Model == "claude-local" }, 5*time.Second, 20*time.Millisecond)
	require.True(t, w.AgentIsReady())
	require.Zero(t, w.AgentQueuedPromptsTotal())
}

func TestAckingReturnedSteersNeedsAClientID(t *testing.T) {
	h := start(t, false)

	_, err := h.client("").Call(t.Context(), "steers.ack", map[string]any{"root_session_id": "r", "ids": []string{"x"}}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

// A job a client first saw in its snapshot, which the publisher never
// published itself, is still published removed when it goes.
func TestAJobSeenOnlyInASnapshotIsPublishedRemoved(t *testing.T) {
	h := start(t, false)
	sess := createSession(t, h.client("tui"))
	bs, err := shell.GetBackgroundShellManager().Start(h.f.Context, t.TempDir(), nil, "sleep 30", "a sleeper")
	require.NoError(t, err)
	t.Cleanup(func() { _ = shell.GetBackgroundShellManager().Kill(bs.ID()) })
	id, err := shell.GetBackgroundShellManager().Publish(h.f.Context, bs.ID(), shell.PublishOptions{SessionID: sess.ID})
	require.NoError(t, err)

	w := attach(t, h)
	go func() { _ = w.Stream(t.Context(), func(tea.Msg) {}) }()
	require.Eventually(t, func() bool { return len(w.ListSessionJobs(sess.ID)) == 1 }, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, shell.GetBackgroundShellManager().Kill(id))
	h.s.Poke()

	require.Eventually(t, func() bool { return len(w.ListSessionJobs(sess.ID)) == 0 }, 5*time.Second, 20*time.Millisecond)
}

func TestReloadPreviewListsTheTurnsAStopWouldPark(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	release := make(chan struct{})
	h.f.Provider.Enqueue(branchfixtureHeld("held", release))
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hi"}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { close(release) })

	var preview api.ReloadPreview
	require.Eventually(t, func() bool {
		_, err := c.Call(t.Context(), "instance.reload_preview", nil, &preview)
		require.NoError(t, err)
		return len(preview.TurnsToStop) == 1
	}, 5*time.Second, 10*time.Millisecond)

	require.Equal(t, []string{sess.ID}, preview.TurnsToStop)
}
