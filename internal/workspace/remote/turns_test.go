package remote_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

func startRun(t *testing.T, f *fakeServer, w *remote.Workspace, turnID string) <-chan error {
	t.Helper()
	f.result("turn.submit", api.TurnTicket{TurnID: turnID, Disposition: "started"})
	done := make(chan error, 1)
	go func() { done <- w.AgentRun(t.Context(), "s1", "hi", agent.QueuedInput{}) }()
	require.Eventually(t, func() bool { return remote.Waiting(w, turnID) }, 5*time.Second, time.Millisecond)
	return done
}

func runResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("AgentRun didn't return")
		return nil
	}
}

func finishTurn(t *testing.T, f *fakeServer, turnID string) {
	t.Helper()
	f.publish(t, api.ScopeSessionPrefix+"s1", api.EventTurnFinished, api.TurnFinished{SessionID: "s1", TurnID: turnID, Outcome: api.OutcomeDone})
}

func TestAgentRunReportsHowItsTurnFinished(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		finished api.TurnFinished
		want     error
	}{
		"done":       {finished: api.TurnFinished{Outcome: api.OutcomeDone}},
		"restarting": {finished: api.TurnFinished{Outcome: api.OutcomeRestarting}, want: workspace.ErrRestarting},
		"failed": {
			finished: api.TurnFinished{Outcome: api.OutcomeFailed, Reason: api.ReasonBusy, Error: "busy"},
			want:     agent.ErrBusy,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			stream(t, w)
			done := startRun(t, f, w, "t1")
			tc.finished.SessionID = "s1"
			tc.finished.TurnID = "t1"

			f.publish(t, api.ScopeSessionPrefix+"s1", api.EventTurnFinished, tc.finished)

			err := runResult(t, done)

			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func resync(t *testing.T, f *fakeServer, epoch string, busy ...api.SessionBusy) {
	t.Helper()
	f.publish(t, "", api.EventResync, nil)
	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{
		api.ScopeGlobal:              {Info: &api.Info{Protocol: api.Protocol, Epoch: epoch}},
		api.ScopeSessionPrefix + "*": {BusyStates: busy},
	}})
}

func TestAResyncToANewEpochSettlesRunsWaitingOnTheOldOne(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		epoch  string
		busy   []api.SessionBusy
		finish string
		want   error
	}{
		"not running": {epoch: "e2", want: workspace.ErrRestarting},
		"another turn running": {
			epoch: "e2", busy: []api.SessionBusy{{SessionID: "s1", Busy: true, TurnID: "e2.t9"}},
			want: workspace.ErrRestarting,
		},
		"still running": {
			epoch: "e2", busy: []api.SessionBusy{{SessionID: "s1", Busy: true, TurnID: "t1"}},
			finish: "t1",
		},
		"resumed": {
			epoch: "e2", busy: []api.SessionBusy{{SessionID: "s1", Busy: true, TurnID: "e2.t1", Resumes: "t1"}},
			finish: "e2.t1",
		},
		"same epoch, finished while the stream was away": {epoch: "e1"},
		"same epoch, still running": {
			epoch: "e1", busy: []api.SessionBusy{{SessionID: "s1", Busy: true, TurnID: "t1"}},
			finish: "t1",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.info.Epoch = "e1"
			w := attach(t, f)
			stream(t, w)
			done := startRun(t, f, w, "t1")

			resync(t, f, tc.epoch, tc.busy...)
			if tc.finish != "" {
				settle(t, w)
				require.True(t, remote.Waiting(w, tc.finish))
				finishTurn(t, f, tc.finish)
			}

			err := runResult(t, done)
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestInfoFollowsANewEpoch(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Epoch = "e1"
	w := attach(t, f)
	stream(t, w)

	resync(t, f, "e2")
	settle(t, w)

	require.Equal(t, "e2", w.Info().Epoch)
}

func TestAResyncToANewEpochSettlesEveryWaitingRun(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		busy   api.SessionBusy
		finish string
	}{
		"still running": {busy: api.SessionBusy{SessionID: "s1", Busy: true, TurnID: "t1"}, finish: "t1"},
		"resumed":       {busy: api.SessionBusy{SessionID: "s1", Busy: true, TurnID: "e2.t1", Resumes: "t1"}, finish: "e2.t1"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.info.Epoch = "e1"
			w := attach(t, f)
			stream(t, w)
			first := startRun(t, f, w, "t1")
			second := startRun(t, f, w, "t2")

			resync(t, f, "e2", tc.busy)

			require.ErrorIs(t, runResult(t, second), workspace.ErrRestarting)
			finishTurn(t, f, tc.finish)
			require.NoError(t, runResult(t, first))
		})
	}
}

func TestAgentRunReturnsWhenItsTurnFinishedBeforeItStartedWaiting(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	finishTurn(t, f, "t1")
	require.Eventually(t, func() bool { return remote.SawTurnFinished(w, "t1") }, 5*time.Second, time.Millisecond)
	f.result("turn.submit", api.TurnTicket{TurnID: "t1", Disposition: "started"})

	done := make(chan error, 1)
	go func() { done <- w.AgentRun(t.Context(), "s1", "hi", agent.QueuedInput{}) }()

	require.NoError(t, runResult(t, done))
}

func TestAPromptTheHostRefusesForItsRestartIsReportedAsRefused(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.errs["turn.submit"] = &api.Error{Reason: api.ReasonRestarting, Message: "anvil is about to restart"}
	w := attach(t, f)

	err := w.AgentRun(t.Context(), "s1", "hi", agent.QueuedInput{Text: "hi"})

	require.ErrorIs(t, err, workspace.ErrRestartRefused)
	require.NotErrorIs(t, err, workspace.ErrRestarting, "nothing carries a refused prompt, so it mustn't read as a stopped turn")
}

func TestAResyncToANewEpochSaysTheHostRestarted(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Epoch = "e1"
	w := attach(t, f)
	msgs := stream(t, w)

	resync(t, f, "e1")
	settle(t, w)
	require.NotContains(t, drain(msgs), remote.HostRestarted{})

	resync(t, f, "e2")
	settle(t, w)
	require.Contains(t, drain(msgs), remote.HostRestarted{})
}

func TestARestartAbandonedInPlaceSaysTheHostIsBack(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	msgs := stream(t, w)

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Ready: true})
	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Ready: true, Draining: true})
	settle(t, w)
	require.NotContains(t, drain(msgs), remote.HostRestarted{})

	f.publish(t, api.ScopeGlobal, api.EventInstanceChanged, api.InstanceState{Ready: true})
	settle(t, w)
	require.Contains(t, drain(msgs), remote.HostRestarted{})
}

func TestAgentRunNotesAdmissionBeforeItsTurnFinishes(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	f.result("turn.submit", api.TurnTicket{TurnID: "t1", Disposition: "started"})
	admitted := make(chan struct{})
	ctx := workspace.WithAdmitted(t.Context(), func() { close(admitted) })
	done := make(chan error, 1)
	go func() { done <- w.AgentRun(ctx, "s1", "hi", agent.QueuedInput{}) }()

	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("AgentRun didn't note the admission")
	}
	require.Empty(t, done, "the turn is still running")
	finishTurn(t, f, "t1")
	require.NoError(t, runResult(t, done))
}

func TestAWriteToAReplacementHostWaitsForItsOwnEpochsEvents(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	for range 3 {
		f.publish(t, api.SessionScope("a"), api.EventSessionBusy, api.SessionBusy{SessionID: "a"})
	}
	settle(t, w)
	f.respondAt("session.rename", "f.1", func() {
		time.Sleep(100 * time.Millisecond)
		f.publishAt(t, "f.1", api.SessionScope("b"), api.EventSessionBusy, api.SessionBusy{SessionID: "b", Busy: true})
	})

	require.NoError(t, w.RenameSession(t.Context(), "s1", "renamed", false))

	require.True(t, w.AgentIsSessionBusy("b"), "the write returns once the new epoch's event is applied")
}

func TestAWriteAnsweredFromARetiredEpochDoesntWaitForIt(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)
	f.publish(t, api.SessionScope("a"), api.EventSessionBusy, api.SessionBusy{SessionID: "a"})
	settle(t, w)
	f.publishAt(t, "f.1", api.SessionScope("b"), api.EventSessionBusy, api.SessionBusy{SessionID: "b", Busy: true})
	f.respondAt("session.rename", "f.1", nil)
	settle(t, w)
	f.respondAt("session.rename", "e.9", nil)
	start := time.Now()

	require.NoError(t, w.RenameSession(t.Context(), "s1", "renamed", false))

	require.Less(t, time.Since(start), time.Second, "the old host's events will never arrive")
}

func TestAHostRemembersTheLast64TurnsThatFinishedBeforeAnyoneWaited(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	stream(t, w)

	for i := range 65 {
		finishTurn(t, f, fmt.Sprintf("t%d", i))
	}
	require.Eventually(t, func() bool { return remote.SawTurnFinished(w, "t64") }, 5*time.Second, time.Millisecond)

	require.False(t, remote.SawTurnFinished(w, "t0"), "the oldest is forgotten")
	require.True(t, remote.SawTurnFinished(w, "t1"))
}

func TestASnapshotOfSomeScopesLeavesRunsWaiting(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.info.Epoch = "e1"
	w := attach(t, f)
	stream(t, w)
	done := startRun(t, f, w, "t1")

	f.publish(t, "", api.EventSnapshot, api.Snapshot{Scopes: map[string]api.ScopeSnapshot{
		api.ScopeGlobal: {Info: &api.Info{Protocol: api.Protocol, Epoch: "e1"}},
	}})
	settle(t, w)

	require.True(t, remote.Waiting(w, "t1"), "a snapshot without every session can't say the turn ended")
	finishTurn(t, f, "t1")
	require.NoError(t, runResult(t, done))
}
