package apiserver_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
)

func TestATurnInASessionAnotherLiveProcessRunsIsRefusedAsWrongHost(t *testing.T) {
	me := jobstore.Runner{InstanceID: "me", PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	h := serve(t, branchfixture.New(t, branchfixture.WithRunnerClaims(me)))
	w := attach(t, h)
	sess, err := w.CreateSession(t.Context(), "held")
	require.NoError(t, err)
	holderPID := os.Getppid()
	token, _ := jobstore.StartToken(holderPID)
	holder := jobstore.Runner{InstanceID: "other", PID: holderPID, StartToken: token}
	_, ok, err := jobstore.NewSessionRunners(h.f.Queries, holder).Claim(t.Context(), sess.ID)
	require.NoError(t, err)
	require.True(t, ok)

	err = w.AgentRun(t.Context(), sess.ID, "hi", agent.QueuedInput{Text: "hi"})
	require.ErrorIs(t, err, agent.ErrWrongHost)
	var wrong *agent.WrongHostError
	require.ErrorAs(t, err, &wrong)
	require.Equal(t, holderPID, wrong.PID)
}
