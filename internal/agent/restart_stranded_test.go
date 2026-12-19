package agent

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

func hostDirForTest(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

func strandedOwner(t *testing.T) jobstore.Runner {
	t.Helper()
	return jobstore.Runner{InstanceID: "crashed", PID: exitedProcessID(t)}
}

func liveOwner() jobstore.Runner {
	token, _ := jobstore.StartToken(os.Getppid())
	return jobstore.Runner{InstanceID: "alive", PID: os.Getppid(), StartToken: token}
}

type resumedSessions struct {
	mu  sync.Mutex
	ids map[string]int
}

func (r *resumedSessions) run(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids[call.SessionID]++
	return agentResultWithText("ok"), nil
}

func (r *resumedSessions) count(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ids[id]
}

func TestAHostResumesTheStrandedMarkersOfItsDirectoryOnly(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	here, elsewhere := hostDirForTest(t), t.TempDir()
	mine, err := env.sessions.Create(t.Context(), "Mine", here)
	require.NoError(t, err)
	theirs, err := env.sessions.Create(t.Context(), "Theirs", elsewhere)
	require.NoError(t, err)
	busy, err := env.sessions.Create(t.Context(), "Busy", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	for _, m := range []restart.Marker{
		{Owner: dead, SessionID: mine.ID, TurnID: "e1.t1"},
		{Owner: dead, SessionID: theirs.ID, TurnID: "e1.t2"},
		{Owner: liveOwner(), SessionID: busy.ID, TurnID: "e2.t1"},
	} {
		require.NoError(t, store.SaveMarker(t.Context(), m))
	}

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Eventually(t, func() bool { return runs.count(mine.ID) == 1 }, 5*time.Second, time.Millisecond)
	require.Never(t, func() bool { return runs.count(theirs.ID)+runs.count(busy.ID) > 0 }, 100*time.Millisecond, 5*time.Millisecond)
	left, err := store.Markers(t.Context(), dead.InstanceID)
	require.NoError(t, err)
	require.Len(t, left, 1)
	require.Equal(t, theirs.ID, left[0].SessionID, "another directory's marker waits for its own host")
	live, err := store.Markers(t.Context(), "alive")
	require.NoError(t, err)
	require.Len(t, live, 1, "a live instance keeps its markers")
}

func TestAHostRestoresTheStrandedPromptsOfItsDirectoryOnly(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	here := hostDirForTest(t)
	mine, err := env.sessions.Create(t.Context(), "Mine", here)
	require.NoError(t, err)
	theirs, err := env.sessions.Create(t.Context(), "Theirs", t.TempDir())
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.CarryPrompts(t.Context(), dead, []restart.Prompt{
		{SessionID: mine.ID, Prompt: "carry on", Text: "carry on"},
		{SessionID: theirs.ID, Prompt: "not here", Text: "not here"},
	}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Eventually(t, func() bool { return runs.count(mine.ID) == 1 }, 5*time.Second, time.Millisecond)
	left, err := store.Prompts(t.Context(), dead.InstanceID)
	require.NoError(t, err)
	require.Len(t, left, 1)
	require.Equal(t, theirs.ID, left[0].SessionID)
}

func TestTheChiefHostResumesOnlyTheChiefsStrandedMarkers(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	here := hostDirForTest(t)
	chief, err := env.sessions.CreateChiefSession(t.Context(), "Chief", here)
	require.NoError(t, err)
	c.cfg.Overrides().ChiefSessionID = chief.ID
	plain, err := env.sessions.Create(t.Context(), "Plain", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: chief.ID, TurnID: "e1.t1"}))
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: plain.ID, TurnID: "e1.t2"}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Eventually(t, func() bool { return runs.count(chief.ID) == 1 }, 5*time.Second, time.Millisecond)
	left, err := store.Markers(t.Context(), dead.InstanceID)
	require.NoError(t, err)
	require.Len(t, left, 1)
	require.Equal(t, plain.ID, left[0].SessionID, "the plain session's marker waits for its directory's plain host")
}

func TestAPlainHostLeavesTheChiefsStrandedMarker(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	here := hostDirForTest(t)
	chief, err := env.sessions.CreateChiefSession(t.Context(), "Chief", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: chief.ID, TurnID: "e1.t1"}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	left, err := store.Markers(t.Context(), dead.InstanceID)
	require.NoError(t, err)
	require.Len(t, left, 1)
}

func TestAHostContinuesTheStrandedBackgroundCallOfAParentItRunsHere(t *testing.T) {
	t.Parallel()
	c, env, restarts, store := newBackgroundRestartCoordinator(t)
	here := hostDirForTest(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	callID, _ := stoppedBackgroundCall(t, env, restarts, dead, parent.ID)
	c.agents.Set("helper|2", newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return agentResultWithText("Fixed it."), nil
	}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	result := queuedResult(t, store, parent.ID)
	require.Equal(t, callID, result.CallID)
	require.Contains(t, result.Text, "Fixed it.")
	require.NotContains(t, result.Text, "interrupted")
	call, err := env.sessions.GetSubagentCall(t.Context(), callID)
	require.NoError(t, err)
	require.Equal(t, session.SubagentCallCompleted, call.State)
}

func TestAHostLeavesAStrandedForegroundChildsMarkerForItsParentsResume(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	here := hostDirForTest(t)
	parent, err := env.sessions.Create(t.Context(), "Parent", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	callID := "msg-1$$call-1"
	child, err := env.sessions.CreateTaskSession(t.Context(), callID, parent.ID, "child")
	require.NoError(t, err)
	require.NoError(t, env.sessions.CreateSubagentCall(t.Context(), session.SubagentCall{ID: callID, SessionID: child.ID, Kind: session.SubagentCallNew}))
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: child.ID, CallID: callID}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	_, ok, err := store.CallMarker(t.Context(), callID)
	require.NoError(t, err)
	require.True(t, ok, "the parent's resumed task call continues the child from it")
}

func TestAHostResumesAStrandedMarkerOfASessionStartedThroughASymlink(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	here, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(here, link))
	mine, err := env.sessions.Create(t.Context(), "Mine", link)
	require.NoError(t, err)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: strandedOwner(t), SessionID: mine.ID, TurnID: "e1.t1"}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Eventually(t, func() bool { return runs.count(mine.ID) == 1 }, 5*time.Second, time.Millisecond)
}

func TestAHostDropsStrandedWorkOverADayOld(t *testing.T) {
	t.Parallel()
	c, env, events, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	here := hostDirForTest(t)
	mine, err := env.sessions.Create(t.Context(), "Mine", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: mine.ID, TurnID: "e1.t1"}))
	require.NoError(t, store.CarryPrompts(t.Context(), dead, []restart.Prompt{{SessionID: mine.ID, Prompt: "next", Text: "next"}}))
	ageCarried(t, env, 25*time.Hour)

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Len(t, runFailures(t, events, 2), 2)
	require.Zero(t, runs.count(mine.ID))
	owners, err := store.Owners(t.Context())
	require.NoError(t, err)
	require.Empty(t, owners)
}

func TestAHostDeletesStrandedWorkOfSessionsThatNoLongerExist(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	here := hostDirForTest(t)
	gone, err := env.sessions.Create(t.Context(), "Gone", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: gone.ID, TurnID: "e1.t1"}))
	require.NoError(t, store.CarryPrompts(t.Context(), dead, []restart.Prompt{{SessionID: gone.ID, Prompt: "next", Text: "next"}}))
	require.NoError(t, env.sessions.Delete(t.Context(), gone.ID))

	require.NoError(t, c.ResumeStranded(t.Context(), t.TempDir()))

	owners, err := store.Owners(t.Context())
	require.NoError(t, err)
	require.Empty(t, owners, "any host deletes what nothing can resume")
}

func TestAResumeDeletesAPromptCarriedForASessionThatNoLongerExists(t *testing.T) {
	t.Parallel()
	c, env, events, store := newRestartCoordinator(t)
	ran := make(chan struct{}, 1)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		ran <- struct{}{}
		return nil, nil
	}))
	gone, err := env.sessions.Create(t.Context(), "Gone", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, []restart.Prompt{{SessionID: gone.ID, Prompt: "next", Text: "next"}}))
	require.NoError(t, env.sessions.Delete(t.Context(), gone.ID))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	prompts, err := store.Prompts(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Empty(t, prompts)
	require.Never(t, func() bool { return len(ran) > 0 || len(events) > 0 }, 100*time.Millisecond, 5*time.Millisecond, "nothing runs, and no one is left to tell")
}

func TestAHostRestoresTheStrandedGrantsAndSteersOfItsDirectoryOnly(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	here := hostDirForTest(t)
	mine, err := env.sessions.Create(t.Context(), "Mine", here)
	require.NoError(t, err)
	theirs, err := env.sessions.Create(t.Context(), "Theirs", t.TempDir())
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.CarryGrants(t.Context(), dead, []restart.Grants{
		{SessionID: mine.ID, AutoApprove: true}, {SessionID: theirs.ID, AutoApprove: true},
	}))
	require.NoError(t, store.CarrySteers(t.Context(), dead, []restart.Steers{
		{RootSessionID: mine.ID, SessionID: "child", Steers: []string{"use v2"}},
		{RootSessionID: theirs.ID, SessionID: "other", Steers: []string{"not here"}},
	}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Equal(t, []permission.SessionGrants{{SessionID: mine.ID, AutoApprove: true}}, exportGrants(env.permissions))
	steers := c.TakeReturnedSteers(mine.ID)
	require.Len(t, steers, 1)
	require.Equal(t, []string{"use v2"}, steers[0].Steers)
	require.Empty(t, c.TakeReturnedSteers(theirs.ID))
	leftGrants, err := store.TakeGrants(t.Context(), dead.InstanceID, func(string) bool { return true })
	require.NoError(t, err)
	require.Equal(t, []restart.Grants{{SessionID: theirs.ID, AutoApprove: true}}, leftGrants, "another directory's grants wait for its own host")
	leftSteers, err := store.TakeSteers(t.Context(), dead.InstanceID, func(string) bool { return true })
	require.NoError(t, err)
	require.Len(t, leftSteers, 1)
	require.Equal(t, theirs.ID, leftSteers[0].RootSessionID)
}

func TestAHostLeavesAnotherDirectorysStrandedWorkOverADayOld(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	theirs, err := env.sessions.Create(t.Context(), "Theirs", t.TempDir())
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: theirs.ID, TurnID: "e1.t1"}))
	require.NoError(t, store.CarryPrompts(t.Context(), dead, []restart.Prompt{{SessionID: theirs.ID, Prompt: "next", Text: "next"}}))
	ageCarried(t, env, 25*time.Hour)

	require.NoError(t, c.ResumeStranded(t.Context(), hostDirForTest(t)))

	markers, err := store.Markers(t.Context(), dead.InstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 1, "its own host reports and drops it")
	prompts, err := store.Prompts(t.Context(), dead.InstanceID)
	require.NoError(t, err)
	require.Len(t, prompts, 1, "its own host reports and drops it")
}

func TestASubmissionResumesItsSessionsStrandedTurnFirstAndOnce(t *testing.T) {
	t.Parallel()
	tests := map[string]func(c *coordinator, sessionID, prompt string) error{
		"SubmitInput": func(c *coordinator, sessionID, prompt string) error {
			_, err := c.SubmitInput(t.Context(), sessionID, prompt, QueuedInput{Text: prompt})
			return err
		},
		"RunInput": func(c *coordinator, sessionID, prompt string) error {
			_, err := c.RunInput(t.Context(), sessionID, prompt, QueuedInput{Text: prompt})
			return err
		},
	}
	for name, submit := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, env, _, store := newRestartCoordinator(t)
			order := &runOrder{}
			c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
				if call.restarted != nil {
					order.add("resume")
				} else {
					order.add(call.Prompt)
				}
				return agentResultWithText("ok"), nil
			}))
			sess, err := env.sessions.Create(t.Context(), "Mine", t.TempDir())
			require.NoError(t, err)
			require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: strandedOwner(t), SessionID: sess.ID, TurnID: "e1.t1"}))

			require.NoError(t, submit(c, sess.ID, "first"))
			require.NoError(t, submit(c, sess.ID, "second"))

			require.Eventually(t, func() bool { return len(order.get()) == 3 }, 5*time.Second, time.Millisecond)
			require.Equal(t, []string{"resume", "first", "second"}, order.get())
		})
	}
}

func TestOpeningASessionAnotherHostRunsLeavesItsStrandedWork(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	q := db.New(env.conn)
	c.admission.runners = jobstore.NewSessionRunners(q, c.restarts.self)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		t.Error("a session another host runs was resumed here")
		return nil, nil
	}))
	sess, err := env.sessions.Create(t.Context(), "Elsewhere", t.TempDir())
	require.NoError(t, err)
	_, ok, err := jobstore.NewSessionRunners(q, liveOwner()).Claim(t.Context(), sess.ID)
	require.NoError(t, err)
	require.True(t, ok)
	dead := strandedOwner(t)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: sess.ID, TurnID: "e1.t1"}))

	require.NoError(t, c.ResumeStrandedSession(t.Context(), sess.ID))

	markers, err := store.Markers(t.Context(), dead.InstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 1)
	require.Zero(t, markers[0].Attempts)
}

func TestAHostDropsTheStrandedGrantsAndSteersOfDeletedSessions(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	here := hostDirForTest(t)
	dead := strandedOwner(t)
	require.NoError(t, store.CarryGrants(t.Context(), dead, []restart.Grants{{SessionID: "deleted", AutoApprove: true}}))
	require.NoError(t, store.CarrySteers(t.Context(), dead, []restart.Steers{{RootSessionID: "deleted", SessionID: "child", Steers: []string{"gone"}}}))

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Empty(t, exportGrants(env.permissions), "a deleted session's grants aren't imported")
	require.Empty(t, c.TakeReturnedSteers("deleted"), "a deleted session's steers aren't returned")
	owners, err := store.Owners(t.Context())
	require.NoError(t, err)
	require.Empty(t, owners, "nothing keeps the dead owner listed")
}

func TestAHostKeepsStrandedWorkExactlyADayOld(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	runs := &resumedSessions{ids: map[string]int{}}
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, runs.run))
	now := time.Now().Truncate(time.Millisecond)
	c.restarts.now = func() time.Time { return now }
	here := hostDirForTest(t)
	mine, err := env.sessions.Create(t.Context(), "Mine", here)
	require.NoError(t, err)
	dead := strandedOwner(t)
	require.NoError(t, store.SaveMarker(t.Context(), restart.Marker{Owner: dead, SessionID: mine.ID, TurnID: "e1.t1"}))
	require.NoError(t, store.CarryPrompts(t.Context(), dead, []restart.Prompt{{SessionID: mine.ID, Prompt: "next", Text: "next"}}))
	_, err = env.conn.ExecContext(t.Context(), "UPDATE resume_markers SET created_at = ?", now.Add(-maxCarryAge).UnixMilli())
	require.NoError(t, err)
	_, err = env.conn.ExecContext(t.Context(), "UPDATE restart_carry SET created_at = ?", now.Add(-maxCarryAge).UnixMilli())
	require.NoError(t, err)

	require.NoError(t, c.ResumeStranded(t.Context(), here))

	require.Eventually(t, func() bool { return runs.count(mine.ID) == 2 }, 5*time.Second, time.Millisecond, "a day to the millisecond isn't over a day")
}
