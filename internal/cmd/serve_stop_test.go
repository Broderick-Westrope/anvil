package cmd

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

func stopSelf() jobstore.Runner {
	return jobstore.Runner{InstanceID: "inst-stop", PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
}

// servedHost is f served as host k1, and a reader of its endpoint.
func servedHost(t *testing.T, f *branchfixture.Fixture) (*apiserver.Listening, func() api.Endpoint) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no unix sockets")
	}
	dataDir := t.TempDir()
	l, err := apiserver.New(f.Context, f.Workspace, "test-build").ListenHost(dataDir, apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l, func() api.Endpoint {
		ep, err := hosts.ReadEndpoint(apiserver.RunDir(dataDir), "k1")
		require.NoError(t, err)
		return ep
	}
}

// parentSession is a top-level session with a title of its own, so no
// title request reaches the scripted provider.
func parentSession(t *testing.T, f *branchfixture.Fixture) string {
	t.Helper()
	s, err := f.Workspace.CreateSession(f.Context, "parent")
	require.NoError(t, err)
	require.NoError(t, f.Sessions.Rename(f.Context, s.ID, "parent", true))
	return s.ID
}

func TestHowAStoppingHostDrains(t *testing.T) {
	tests := map[hosts.StopReason]hostDrain{
		hosts.StopIdle:   {deadline: 2 * time.Minute},
		hosts.StopAsked:  {deadline: 2 * time.Minute},
		hosts.StopSignal: {deadline: 10 * time.Second, opts: agent.DrainOptions{NoCompactionExtension: true, GrantsFirst: true}},
	}
	for reason, want := range tests {
		t.Run(string(reason), func(t *testing.T) {
			require.Equal(t, want, drainFor(reason))
		})
	}
}

func TestAnIdleHostSaysItIsStoppingThenStopsServingAndDrains(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(stopSelf()))
	l, endpoint := servedHost(t, f)
	sessionID := parentSession(t, f)
	started := make(chan struct{})
	release := make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "done", Started: started, Release: release})
	submitter := f.Coordinator.(agent.TurnSubmitter)
	_, err := submitter.SubmitInput(f.Context, sessionID, "first", agent.QueuedInput{Text: "first"})
	require.NoError(t, err)
	<-started
	_, err = submitter.SubmitInput(f.Context, sessionID, "later", agent.QueuedInput{Text: "later"})
	require.NoError(t, err)
	time.AfterFunc(50*time.Millisecond, func() { close(release) })

	require.NoError(t, stopHost(f.Context, l, f.Workspace.App(), drainFor(hosts.StopIdle)))

	require.Equal(t, api.HostStopping, endpoint().State)
	_, err = apiclient.New(l.Endpoint.Socket, "window").Info(t.Context())
	require.Error(t, err, "the host no longer serves")
	prompts, err := restart.NewStore(f.Queries).Prompts(f.Context, stopSelf().InstanceID)
	require.NoError(t, err)
	require.Len(t, prompts, 1, "the next host for the directory gets the queued prompt")
}

func TestASIGTERMStopCarriesPromptsAndGrantsThenCancelsTurnsAtItsDeadline(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(stopSelf()))
	l, _ := servedHost(t, f)
	sessionID := parentSession(t, f)
	f.Permissions.AutoApproveSession(sessionID)
	started := make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "never sent", Started: started, Release: make(chan struct{})})
	_, err := f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "think hard", agent.QueuedInput{Text: "think hard"})
	require.NoError(t, err)
	<-started
	_, err = f.Coordinator.(agent.TurnSubmitter).SubmitInput(f.Context, sessionID, "queued", agent.QueuedInput{Text: "queued"})
	require.NoError(t, err)
	plan := drainFor(hosts.StopSignal)
	plan.deadline = 50 * time.Millisecond

	require.NoError(t, stopHost(f.Context, l, f.Workspace.App(), plan))

	store := restart.NewStore(f.Queries)
	prompts, err := store.Prompts(f.Context, stopSelf().InstanceID)
	require.NoError(t, err)
	require.Len(t, prompts, 1)
	grants, err := store.TakeGrants(f.Context, stopSelf().InstanceID)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	markers, err := store.Markers(f.Context, stopSelf().InstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 1)
	require.False(t, markers[0].LastStepFinished, "the deadline cut the step off")
}

func TestAHostWhoseDirectoryWentCancelsItsTurnsAndLeavesNothingToResume(t *testing.T) {
	f := branchfixture.New(t, branchfixture.WithRestarts(stopSelf()))
	l, endpoint := servedHost(t, f)
	sessionID := parentSession(t, f)
	started := make(chan struct{})
	f.Provider.Enqueue(branchfixture.Response{Text: "never sent", Started: started, Release: make(chan struct{})})
	submitter := f.Coordinator.(agent.TurnSubmitter)
	_, err := submitter.SubmitInput(f.Context, sessionID, "think hard", agent.QueuedInput{Text: "think hard"})
	require.NoError(t, err)
	<-started
	_, err = submitter.SubmitInput(f.Context, sessionID, "queued", agent.QueuedInput{Text: "queued"})
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- abandonHost(f.Context, l, f.Workspace.App(), "/repo/wt was removed") }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the host waited on its turn")
	}

	require.Equal(t, api.HostStopping, endpoint().State)
	require.False(t, f.Coordinator.IsBusy())
	store := restart.NewStore(f.Queries)
	markers, err := store.Markers(f.Context, stopSelf().InstanceID)
	require.NoError(t, err)
	require.Empty(t, markers)
	prompts, err := store.Prompts(f.Context, stopSelf().InstanceID)
	require.NoError(t, err)
	require.Empty(t, prompts)
}
