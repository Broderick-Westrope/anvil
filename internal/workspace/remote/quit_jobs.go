package remote

import (
	"context"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

// QuitJobs returns the host's running shell jobs when this window is its
// last client, which the quit prompt asks to keep or stop; nil when
// another client is attached, since the host isn't left alone.
func (w *Workspace) QuitJobs(ctx context.Context) ([]shell.JobInfo, error) {
	var count api.ClientCount
	if _, err := w.c.Call(ctx, "client.count", nil, &count); err != nil {
		return nil, err
	}
	if count.Clients > 1 {
		return nil, nil
	}
	return w.RunningJobs(), nil
}

// KeepJobs marks shell jobs kept, so they run on after this window quits
// and keep the host up until they end.
func (w *Workspace) KeepJobs(ctx context.Context, ids []string) error {
	return w.call(ctx, "job.keep", map[string]any{"ids": ids}, nil)
}

func (w *Workspace) KillJobs(ctx context.Context, ids []string) error {
	return w.call(ctx, "job.kill", map[string]any{"ids": ids}, nil)
}

// BackgroundTasksOutliveWindow reports that this window's background task
// calls run on after it quits: they run in the host, which stays up while
// any does.
func (*Workspace) BackgroundTasksOutliveWindow() bool { return true }
