package agent

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/dbtest"
)

func TestADrainWaitsTwoMinutesForTurnsAndFiveSecondsForThemToUnwind(t *testing.T) {
	t.Parallel()
	require.Equal(t, 2*time.Minute, DefaultDrainDeadline)
	require.Equal(t, 5*time.Second, drainUnwindWait)
}

func TestAJoiningDrainOnlyEverTightensTheRun(t *testing.T) {
	t.Parallel()
	cancels := DrainOptions{NoCompactionExtension: true}
	tests := map[string]struct {
		start, join DrainOptions
		wantExtend  bool
		wantChanged bool
	}{
		"neither cancels compactions":  {wantExtend: true},
		"the join cancels compactions": {join: cancels, wantChanged: true},
		"both cancel compactions":      {start: cancels, join: cancels},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := newDrainRun(time.Minute, tc.start)
			_, _, changed := run.state()

			run.tighten(time.Hour, tc.join)
			_, extend, _ := run.state()
			require.Equal(t, tc.wantExtend, extend)
			select {
			case <-changed:
				require.True(t, tc.wantChanged, "the run reported a change it didn't make")
			default:
				require.False(t, tc.wantChanged, "the run didn't report its change")
			}
		})
	}
}

func TestWaitingForTurnsEndsWhenTheDrainIsCancelled(t *testing.T) {
	t.Parallel()
	c := &coordinator{admission: newAdmission(t.Context())}
	release, done := runBlocked(t, c.admission, "s")
	defer func() { release(); require.NoError(t, <-done) }()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	waits := 0
	idle := c.waitIdleUntil(ctx, newDrainRun(time.Hour, DrainOptions{}), func() (time.Time, bool) {
		waits++
		return time.Now().Add(time.Hour), waits > 1
	})
	require.False(t, idle)
	require.Equal(t, 1, waits, "a cancelled drain isn't a tightened deadline to wait for again")
}

// plainPermissions is a permission service that can't carry session
// grants across a restart.
type plainPermissions struct{ permission.Service }

func TestPermissionsThatCannotCarryGrantsSkipThem(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	sess, err := env.sessions.Create(t.Context(), "Granted", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.CarryGrants(t.Context(), c.restarts.self, []restart.Grants{{SessionID: sess.ID, AutoApprove: true}}))
	c.permissions = plainPermissions{}

	require.NoError(t, c.carryGrants(t.Context()))
	require.NoError(t, c.restoreGrants(t.Context(), testInstanceID, func(string) bool { return true }))
}

func carriedPromptIDs(t *testing.T, store *restart.Store) map[string]int64 {
	t.Helper()
	prompts, err := store.Prompts(t.Context(), testInstanceID)
	require.NoError(t, err)
	ids := map[string]int64{}
	for _, p := range prompts {
		ids[p.SessionID] = p.ID
	}
	return ids
}

// Each prompt a restart carried is restored or dropped on its own: one
// that can't be restored doesn't hold back those after it.
func TestEveryCarriedPromptIsRestoredWhateverHappensToThoseBeforeIt(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	q := db.New(env.conn)
	c.admission.runners = jobstore.NewSessionRunners(q, c.restarts.self)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	sessions := map[string]string{}
	var prompts []restart.Prompt
	for _, name := range []string{"gone", "elsewhere", "old", "spent", "vanishing", "refused", "last"} {
		sess, err := env.sessions.Create(t.Context(), name, t.TempDir())
		require.NoError(t, err)
		sessions[name] = sess.ID
		prompts = append(prompts, restart.Prompt{SessionID: sess.ID, Prompt: name, Text: name})
	}
	require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, prompts))
	ids := carriedPromptIDs(t, store)
	require.NoError(t, env.sessions.Delete(t.Context(), sessions["gone"]))
	_, err := env.conn.ExecContext(t.Context(), "UPDATE restart_carry SET created_at = ? WHERE id = ?",
		time.Now().Add(-25*time.Hour).UnixMilli(), ids[sessions["old"]])
	require.NoError(t, err)
	for range maxResumeAttempts {
		_, err := store.AttemptCarried(t.Context(), ids[sessions["spent"]])
		require.NoError(t, err)
	}
	for range maxResumeAttempts - 1 {
		_, err := store.AttemptCarried(t.Context(), ids[sessions["last"]])
		require.NoError(t, err)
	}
	_, ok, err := jobstore.NewSessionRunners(q, liveOwner()).Claim(t.Context(), sessions["refused"])
	require.NoError(t, err)
	require.True(t, ok)

	err = c.restorePrompts(t.Context(), testInstanceID, func(sessionID string) bool {
		if sessionID == sessions["vanishing"] {
			// Another host restores it first.
			require.NoError(t, store.DeleteCarried(t.Context(), ids[sessionID]))
		}
		return sessionID != sessions["elsewhere"]
	})
	require.ErrorIs(t, err, ErrWrongHost)

	require.Eventually(t, func() bool { return runs.count(sessions["last"]) == 1 }, 5*time.Second, time.Millisecond)
	for _, name := range []string{"elsewhere", "old", "spent", "vanishing", "refused"} {
		require.Zero(t, runs.count(sessions[name]), name)
	}
	left := carriedPromptIDs(t, store)
	require.Contains(t, left, sessions["elsewhere"])
	require.Contains(t, left, sessions["refused"])
	require.Len(t, left, 2)
}

// Each stranded turn resumes on its own: one already resumed, or on a
// subagent session, doesn't hold back those after it.
func TestEveryStrandedTurnResumesWhateverHappensToThoseBeforeIt(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	sessions := map[string]string{}
	for _, name := range []string{"resumed", "last"} {
		sess, err := env.sessions.Create(t.Context(), name, t.TempDir())
		require.NoError(t, err)
		sessions[name] = sess.ID
	}
	child, err := env.sessions.CreateTaskSession(t.Context(), "msg$$call", sessions["last"], "child")
	require.NoError(t, err)
	for _, id := range []string{sessions["resumed"], child.ID, sessions["last"]} {
		require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: c.restarts.self, SessionID: id, TurnID: "e1.t1"}))
	}
	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 3)
	c.restarts.resumed.Store(markers[0].ID, struct{}{})
	for range maxResumeAttempts - 1 {
		_, err := store.Attempt(t.Context(), markers[2].ID)
		require.NoError(t, err)
	}

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	require.Eventually(t, func() bool { return runs.count(sessions["last"]) == 1 }, 5*time.Second, time.Millisecond)
	require.Zero(t, runs.count(sessions["resumed"]))
	require.Zero(t, runs.count(child.ID), "a subagent's turn resumes through its parent's task call")
	left, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Len(t, left, 1, "only the marker resumed earlier is left")
	require.Equal(t, sessions["resumed"], left[0].SessionID)
}

func TestABackgroundCallContinuesOnItsLastAttempt(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	callID, _ := stoppedBackgroundCall(t, env, restarts, c.restarts.self, parent.ID)
	markers, err := restarts.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	for range maxResumeAttempts - 1 {
		_, err := restarts.Attempt(t.Context(), markers[0].ID)
		require.NoError(t, err)
	}
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("Fixed it."), nil
	}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	require.Equal(t, callID, queuedResult(t, store, parent.ID).CallID)
}

// A resume due to compact whose conversation moved on neither compacts
// nor continues.
func TestAResumeDueToCompactStopsWhenItsDeferredCallsHaveNowhereToGo(t *testing.T) {
	t.Parallel()
	c, env, _, _ := newRestartCoordinator(t)
	model := &recordingModel{}
	c.setOrchestratorForTest(turnAgent(env, model, "system", 100, okTool("work")))
	sess, err := env.sessions.Create(t.Context(), "Moved", t.TempDir())
	require.NoError(t, err)
	_, err = env.messages.AppendToLeaf(t.Context(), sess.ID, message.CreateMessageParams{
		Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "moved on"}},
	})
	require.NoError(t, err)

	result, err := c.resumeOwned(t.Context(), restart.Marker{
		SessionID: sess.ID, LeafMessageID: "before-the-move", DueToCompact: true,
		DeferredCalls: []restart.DeferredCall{{ToolCallID: "c", ToolName: "work", Input: "{}"}},
	})
	require.NoError(t, err)
	require.Nil(t, result)
	require.Empty(t, model.recorded())
}

func TestOnlyATopLevelSessionInTheDirectoryIsStrandedHere(t *testing.T) {
	t.Parallel()
	c, env, _, _ := newRestartCoordinator(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	child, err := env.sessions.CreateTaskSession(t.Context(), "msg$$call", parent.ID, "child")
	require.NoError(t, err)
	everywhere := func(session.Session) bool { return true }

	require.True(t, c.strandedHere(t.Context(), parent.ID, everywhere))
	require.False(t, c.strandedHere(t.Context(), child.ID, everywhere))
	require.False(t, c.strandedHere(t.Context(), "missing", everywhere))
}

func TestASessionWithNothingStrandedIsNotClaimed(t *testing.T) {
	t.Parallel()
	c, env, _, _ := newRestartCoordinator(t)
	c.admission.runners = jobstore.NewSessionRunners(db.New(env.conn), c.restarts.self)
	var claims atomic.Int32
	c.admission.setClaimObserver(func() { claims.Add(1) })
	sess, err := env.sessions.Create(t.Context(), "Idle", t.TempDir())
	require.NoError(t, err)

	require.NoError(t, c.ResumeStrandedSession(t.Context(), sess.ID))
	require.Zero(t, claims.Load())
}

// closedRestartStore returns a restart store whose database is closed, so
// every call fails.
func closedRestartStore(t *testing.T) *restart.Store {
	t.Helper()
	dataDir := dbtest.DataDir(t)
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	require.NoError(t, conn.Close())
	return restart.NewStore(db.New(conn))
}

// Not parallel: it captures the default logger.
func TestRestartFailuresNobodyWaitsOnAreLogged(t *testing.T) {
	t.Run("a marker that can't be deleted", func(t *testing.T) {
		logs := captureLogs(t)
		r := &restarts{store: closedRestartStore(t)}
		r.spend(t.Context(), restart.Marker{SessionID: "s"})
		require.Empty(t, logs.String(), "a marker never saved has nothing to delete")
		r.spend(t.Context(), restart.Marker{ID: 1, SessionID: "s"})
		require.Contains(t, logs.String(), "Failed to delete a resumed turn's marker")
	})
	t.Run("a dropped turn its session can't record", func(t *testing.T) {
		logs := captureLogs(t)
		c, env, _, _ := newRestartCoordinator(t)
		sess, err := env.sessions.Create(t.Context(), "Dropped", t.TempDir())
		require.NoError(t, err)
		c.reportDropped(t.Context(), sess.ID, errors.New("dropped"))
		require.NotContains(t, logs.String(), "Failed to record work a restart dropped")
		c.reportDropped(t.Context(), "missing", errors.New("dropped"))
		require.Contains(t, logs.String(), "Failed to record work a restart dropped")
	})
	t.Run("stranded work that can't be recovered", func(t *testing.T) {
		logs := captureLogs(t)
		c, env, _, _ := newRestartCoordinator(t)
		sess, err := env.sessions.Create(t.Context(), "Stranded", t.TempDir())
		require.NoError(t, err)
		c.resumeStrandedBefore(t.Context(), sess.ID)
		require.NotContains(t, logs.String(), "Failed to recover work")
		c.restarts.store = closedRestartStore(t)
		c.resumeStrandedBefore(t.Context(), sess.ID)
		require.Contains(t, logs.String(), "Failed to recover work a dead Anvil process left in the session")
	})
}

func TestStrandedSteersForAnotherSessionDontHoldBackThoseAfterThem(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	elsewhere, err := env.sessions.Create(t.Context(), "Elsewhere", t.TempDir())
	require.NoError(t, err)
	mine, err := env.sessions.Create(t.Context(), "Mine", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.CarrySteers(t.Context(), c.restarts.self, []restart.Steers{
		{RootSessionID: elsewhere.ID, SessionID: "child-a", Steers: []string{"not here"}},
		{RootSessionID: mine.ID, SessionID: "child-b", Steers: []string{"here"}},
	}))

	require.NoError(t, c.restoreSteers(t.Context(), testInstanceID, func(id string) bool { return id == mine.ID }))

	require.Empty(t, c.TakeReturnedSteers(elsewhere.ID))
	returned := c.TakeReturnedSteers(mine.ID)
	require.Len(t, returned, 1)
	require.Equal(t, []string{"here"}, returned[0].Steers)
}
