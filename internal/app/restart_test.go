package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

// drainRecorder records drains, running each one's start hook.
type drainRecorder struct {
	agent.Coordinator
	deadline time.Duration
	opts     agent.DrainOptions
	resumed  bool
}

func (d *drainRecorder) Drain(_ context.Context, deadline time.Duration, opts agent.DrainOptions) error {
	d.deadline, d.opts = deadline, opts
	if opts.AtStart != nil {
		opts.AtStart()
	}
	return nil
}

func (d *drainRecorder) ResumeAfterRestart(context.Context) error {
	d.resumed = true
	return nil
}

type completedJobs struct{ infos chan shell.JobInfo }

func (c completedJobs) JobCompleted(info shell.JobInfo, _ string)        { c.infos <- info }
func (completedJobs) WatchReplaced(string, uint64)                        {}
func (completedJobs) PatternMatched(shell.JobInfo, uint64, string)        {}

func TestDrainKillsShellJobsForTheRestartOnceAdmissionStops(t *testing.T) {
	t.Parallel()
	mgr := shell.NewBackgroundShellManager()
	sink := completedJobs{infos: make(chan shell.JobInfo, 1)}
	mgr.SetEventSink(sink)
	bs, err := mgr.Start(context.Background(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	_, err = mgr.Publish(t.Context(), bs.ID(), shell.PublishOptions{SessionID: "sess", Origin: shell.OriginExplicit})
	require.NoError(t, err)
	require.Len(t, restartJobs(mgr), 1, "the restart lists the job it will kill")
	coord := &drainRecorder{}
	app := &App{AgentCoordinator: coord}

	require.NoError(t, app.drain(t.Context(), mgr, agent.DefaultDrainDeadline, agent.DrainOptions{}))

	require.Equal(t, agent.DefaultDrainDeadline, coord.deadline)
	require.True(t, bs.IsDone())
	select {
	case info := <-sink.infos:
		require.Equal(t, shell.EndRestart, info.EndReason)
	case <-time.After(slowRunnerTimeout):
		t.Fatal("the job's session never heard it ended")
	}
	require.Empty(t, restartJobs(mgr))

	require.NoError(t, app.ResumeAfterRestart(t.Context()))
	require.True(t, coord.resumed)
}
