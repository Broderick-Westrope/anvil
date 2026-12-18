package model

import (
	"context"
	"log/slog"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// quitJobsTimeout bounds each call the quit makes to the host.
const quitJobsTimeout = 5 * time.Second

// quitJobsWorkspace is a window attached to a host, whose shell jobs run
// on after the window quits.
type quitJobsWorkspace interface {
	// QuitJobs returns the host's running jobs when this window is its
	// last client, else nil.
	QuitJobs(ctx context.Context) ([]shell.JobInfo, error)
	KeepJobs(ctx context.Context, ids []string) error
	KillJobs(ctx context.Context, ids []string) error
}

// quitJobs asks the last window on a host, as it quits, whether to keep
// the host's shell jobs running or stop them. A standalone window's jobs
// end with it, so it never asks.
type quitJobs struct {
	host featureHost
	com  *common.Common
	// ws is nil in a standalone window.
	ws quitJobsWorkspace
	// jobs are the jobs being asked about.
	jobs []shell.JobInfo
	// settled is set once this quit's jobs are dealt with, so the quit
	// goes on.
	settled bool
}

type (
	// quitJobsCheckedMsg carries the jobs to ask about, if any.
	quitJobsCheckedMsg struct {
		jobs []shell.JobInfo
		err  error
	}
	// quitJobsSettledMsg reports the host kept or stopped the jobs.
	quitJobsSettledMsg struct{ err error }
)

func newQuitJobs(host featureHost, com *common.Common, ws any) *quitJobs {
	attached, _ := ws.(quitJobsWorkspace)
	return &quitJobs{host: host, com: com, ws: attached}
}

// HandleAction implements feature. A confirmed quit first asks the host
// whether this is its last window and which jobs it runs.
func (f *quitJobs) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	switch action := action.(type) {
	case dialog.ActionQuit:
		if f.ws == nil || f.settled {
			return nil, false
		}
		return f.check, true
	case dialog.ActionQuitJobs:
		f.host.Dialogs().CloseDialog(dialog.QuitJobsID)
		return f.settle(action.Keep), true
	}
	return nil, false
}

func (f *quitJobs) check() tea.Msg {
	ctx, cancel := context.WithTimeout(context.Background(), quitJobsTimeout)
	defer cancel()
	jobs, err := f.ws.QuitJobs(ctx)
	return quitJobsCheckedMsg{jobs: jobs, err: err}
}

func (f *quitJobs) settle(keep bool) tea.Cmd {
	ids := make([]string, 0, len(f.jobs))
	for _, job := range f.jobs {
		ids = append(ids, job.ID)
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), quitJobsTimeout)
		defer cancel()
		if keep {
			return quitJobsSettledMsg{err: f.ws.KeepJobs(ctx, ids)}
		}
		return quitJobsSettledMsg{err: f.ws.KillJobs(ctx, ids)}
	}
}

// HandleMsg implements feature.
func (f *quitJobs) HandleMsg(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case quitJobsCheckedMsg:
		if msg.err != nil {
			slog.Warn("Failed to ask the host about its shell jobs at quit; quitting without asking", "error", msg.err)
		}
		if len(msg.jobs) == 0 {
			f.settled = true
			return f.host.Quit(), true
		}
		f.jobs = msg.jobs
		labels := make([]string, 0, len(msg.jobs))
		for _, job := range msg.jobs {
			labels = append(labels, job.Command)
		}
		dialogs := f.host.Dialogs()
		dialogs.CloseDialog(dialog.CommandsID)
		dialogs.CloseDialog(dialog.QuitID)
		dialogs.OpenDialog(dialog.NewQuitJobs(f.com, labels))
		return nil, true
	case quitJobsSettledMsg:
		if msg.err != nil {
			return util.ReportError(msg.err), true
		}
		f.settled = true
		return f.host.Quit(), true
	}
	return nil, false
}

// Observe implements feature.
func (*quitJobs) Observe(tea.Msg) tea.Cmd { return nil }

// HandleKey implements feature.
func (*quitJobs) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool) { return nil, false }
