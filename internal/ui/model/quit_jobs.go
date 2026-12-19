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

const quitJobsTimeout = 5 * time.Second

type quitJobsWorkspace interface {
	QuitJobs(ctx context.Context) ([]shell.JobInfo, error)
	KeepJobs(ctx context.Context, ids []string) error
	KillJobs(ctx context.Context, ids []string) error
}

type quitJobs struct {
	host    featureHost
	com     *common.Common
	ws      quitJobsWorkspace
	jobs    []shell.JobInfo
	settled bool
}

type (
	quitJobsCheckedMsg struct {
		jobs []shell.JobInfo
		err  error
	}
	quitJobsSettledMsg struct{ err error }
)

func newQuitJobs(host featureHost, com *common.Common, ws any) *quitJobs {
	attached, _ := ws.(quitJobsWorkspace)
	return &quitJobs{host: host, com: com, ws: attached}
}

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

func (f *quitJobs) HandleMsg(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case quitJobsCheckedMsg:
		if msg.err != nil {
			slog.Warn("Failed to ask the host about its shell jobs at quit; quitting without asking", "error", msg.err)
			msg.jobs = nil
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

func (*quitJobs) Observe(tea.Msg) tea.Cmd { return nil }

func (*quitJobs) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool) { return nil, false }
