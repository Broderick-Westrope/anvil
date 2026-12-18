package remote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

// startRun submits a prompt that starts turn turnID and returns what
// AgentRun returns.
func startRun(t *testing.T, f *fakeServer, w *remote.Workspace, turnID string) <-chan error {
	t.Helper()
	f.result("turn.submit", api.TurnTicket{TurnID: turnID, Disposition: "started"})
	done := make(chan error, 1)
	go func() { done <- w.AgentRun(t.Context(), "s1", "hi", agent.QueuedInput{}) }()
	require.Eventually(t, func() bool { return len(f.callsTo("turn.submit")) == 1 }, 5*time.Second, time.Millisecond)
	return done
}

// awaitRun publishes events with publish until the run returns, since the
// run may not yet wait on its turn when the first lot arrives.
func awaitRun(t *testing.T, done <-chan error, publish func()) error {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		publish()
		select {
		case err := <-done:
			return err
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			t.Fatal("AgentRun didn't return")
		}
	}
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

			err := awaitRun(t, done, func() { f.publish(t, api.ScopeSessionPrefix+"s1", api.EventTurnFinished, tc.finished) })

			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
		})
	}
}
