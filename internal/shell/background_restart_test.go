package shell

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestKillForRestartTellsTheJobsSessionItEndedForARestart(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	sink := newFakeSink()
	m.SetEventSink(sink)
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	_, err = m.Publish(t.Context(), bs.ID(), PublishOptions{SessionID: "s", Origin: OriginExplicit})
	require.NoError(t, err)

	exited, abandoned := m.KillForRestart(t.Context())

	require.Equal(t, []string{bs.ID()}, exited)
	require.Empty(t, abandoned)
	call := sink.next(t)
	require.Equal(t, "completed", call.kind)
	require.Equal(t, EndRestart, call.info.EndReason)
	require.Equal(t, "killed for an Anvil restart", JobOutcome(call.info))
}

func TestKillForRestartLeavesForegroundShellsRunning(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	fg, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Kill(fg.ID()) })

	exited, abandoned := m.KillForRestart(t.Context())

	require.Empty(t, exited)
	require.Empty(t, abandoned)
	require.False(t, fg.IsDone())
	require.True(t, m.AnyRunning())
}

func TestAShellPublishedWhileARestartDrainsIsKilledForIt(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	sink := newFakeSink()
	m.SetEventSink(sink)
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	m.KillForRestart(t.Context())

	_, err = m.Publish(t.Context(), bs.ID(), PublishOptions{SessionID: "s", Origin: OriginAuto})
	require.NoError(t, err)

	call := sink.next(t)
	require.Equal(t, EndRestart, call.info.EndReason)
	require.True(t, bs.IsDone())
}

func TestAShellPublishedAfterAnAbandonedDrainKeepsRunning(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Kill(bs.ID()) })
	m.KillForRestart(t.Context())
	m.EndRestart()

	id, err := m.Publish(t.Context(), bs.ID(), PublishOptions{SessionID: "s", Origin: OriginAuto})
	require.NoError(t, err)

	require.Never(t, bs.IsDone, 200*time.Millisecond, 10*time.Millisecond)
	require.Len(t, m.ListRunning(), 1)
	require.Equal(t, id, m.ListRunning()[0].ID)
}

func TestWaitOutRestartReturnsAtOnceWithNoDrain(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Kill(bs.ID()) })

	require.NoError(t, m.WaitOutRestart(bounded(t), bs))
}

func TestWaitOutRestartWaitsForTheShellWhileADrainRuns(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 0.3", "")
	require.NoError(t, err)
	m.KillForRestart(t.Context())

	require.NoError(t, m.WaitOutRestart(bounded(t), bs))

	require.True(t, bs.IsDone())
}

func TestWaitOutRestartReturnsWhenTheDrainIsAbandoned(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Kill(bs.ID()) })
	m.KillForRestart(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.WaitOutRestart(t.Context(), bs) }()

	m.EndRestart()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the wait never returned after the drain was abandoned")
	}
	require.False(t, bs.IsDone())
}

func TestWaitOutRestartStopsWithItsContext(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Kill(bs.ID()) })
	m.KillForRestart(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.ErrorIs(t, m.WaitOutRestart(ctx, bs), context.Canceled)
}

func TestAnyRunningSeesForegroundShellsAndJobs(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	require.False(t, m.AnyRunning())

	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	require.True(t, m.AnyRunning(), "a foreground shell")

	_, err = m.Publish(t.Context(), bs.ID(), PublishOptions{SessionID: "s", Origin: OriginExplicit})
	require.NoError(t, err)
	require.True(t, m.AnyRunning(), "a job")

	m.KillAll(t.Context())
	require.False(t, m.AnyRunning())
}

func TestKillForRestartDropsTheAliasesOfTheJobsItKills(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	key := bs.ID()
	_, err = m.Publish(t.Context(), key, PublishOptions{SessionID: "s", Origin: OriginExplicit})
	require.NoError(t, err)

	m.KillForRestart(t.Context())

	_, ok := m.Get(key)
	require.False(t, ok)
	m.mu.Lock()
	defer m.mu.Unlock()
	require.Empty(t, m.aliases)
}

func bounded(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}
