package model

import (
	"context"
	"errors"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
)

type quitJobsHost struct {
	jobs     []shell.JobInfo
	checkErr error
	kept     [][]string
	killed   [][]string
}

func (h *quitJobsHost) QuitJobs(context.Context) ([]shell.JobInfo, error) {
	return h.jobs, h.checkErr
}

func (h *quitJobsHost) KeepJobs(_ context.Context, ids []string) error {
	h.kept = append(h.kept, ids)
	return nil
}

func (h *quitJobsHost) KillJobs(_ context.Context, ids []string) error {
	h.killed = append(h.killed, ids)
	return nil
}

type standaloneWorkspace struct{}

func newQuitJobsFixture(t *testing.T, ws any) (*quitJobs, *fakeHost) {
	t.Helper()
	s := styles.TokyoNight()
	host := &fakeHost{overlay: dialog.NewOverlay()}
	return newQuitJobs(host, &common.Common{Styles: &s}, ws), host
}

func run(t *testing.T, f *quitJobs, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	require.NotNil(t, cmd)
	next, claimed := f.HandleMsg(cmd())
	require.True(t, claimed)
	return next
}

func TestAStandaloneWindowQuitsWithoutAskingAboutJobs(t *testing.T) {
	t.Parallel()
	f, _ := newQuitJobsFixture(t, standaloneWorkspace{})

	_, claimed := f.HandleAction(dialog.ActionQuit{})

	require.False(t, claimed)
}

func TestTheLastWindowIsAskedToKeepOrStopTheHostsJobs(t *testing.T) {
	t.Parallel()
	ws := &quitJobsHost{jobs: []shell.JobInfo{{ID: "J1", Command: "npm run dev"}}}
	f, host := newQuitJobsFixture(t, ws)
	host.overlay.OpenDialog(dialog.NewQuit(&common.Common{Styles: f.com.Styles}, "", nil, false))

	cmd, claimed := f.HandleAction(dialog.ActionQuit{})
	require.True(t, claimed)
	require.Nil(t, run(t, f, cmd))

	require.True(t, host.overlay.ContainsDialog(dialog.QuitJobsID))
	require.False(t, host.overlay.ContainsDialog(dialog.QuitID), "the quit confirmation gives way to the question")
	require.Zero(t, host.quits)
}

func TestAWindowThatIsNotTheLastQuitsWithoutAsking(t *testing.T) {
	t.Parallel()
	f, host := newQuitJobsFixture(t, &quitJobsHost{})

	cmd, claimed := f.HandleAction(dialog.ActionQuit{})
	require.True(t, claimed)
	run(t, f, cmd)

	require.False(t, host.overlay.ContainsDialog(dialog.QuitJobsID))
	require.Equal(t, 1, host.quits)
}

func TestAWindowThatCantAskTheHostAboutItsJobsQuitsWithoutAsking(t *testing.T) {
	t.Parallel()
	ws := &quitJobsHost{jobs: []shell.JobInfo{{ID: "J1", Command: "npm run dev"}}, checkErr: errors.New("host gone")}
	f, host := newQuitJobsFixture(t, ws)

	cmd, claimed := f.HandleAction(dialog.ActionQuit{})
	require.True(t, claimed)
	run(t, f, cmd)

	require.False(t, host.overlay.ContainsDialog(dialog.QuitJobsID))
	require.Equal(t, 1, host.quits)
}

func TestQuitJobsGivesTheHostFiveSecondsToAnswer(t *testing.T) {
	t.Parallel()
	require.Equal(t, 5*time.Second, quitJobsTimeout)
}

func TestKeepingOrStoppingTheJobsThenQuits(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		keep                 bool
		wantKept, wantKilled [][]string
	}{
		"keep": {keep: true, wantKept: [][]string{{"J1", "J2"}}},
		"stop": {keep: false, wantKilled: [][]string{{"J1", "J2"}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := &quitJobsHost{jobs: []shell.JobInfo{{ID: "J1", Command: "npm run dev"}, {ID: "J2", Command: "tail -f log"}}}
			f, host := newQuitJobsFixture(t, ws)
			cmd, _ := f.HandleAction(dialog.ActionQuit{})
			run(t, f, cmd)

			cmd, claimed := f.HandleAction(dialog.ActionQuitJobs{Keep: tc.keep})
			require.True(t, claimed)
			run(t, f, cmd)

			require.Equal(t, tc.wantKept, ws.kept)
			require.Equal(t, tc.wantKilled, ws.killed)
			require.False(t, host.overlay.ContainsDialog(dialog.QuitJobsID))
			require.Equal(t, 1, host.quits)
			_, claimed = f.HandleAction(dialog.ActionQuit{})
			require.False(t, claimed, "a quit the jobs are settled for goes on as usual")
		})
	}
}

type attachedTestWorkspace struct {
	*uiTestWorkspace
	*quitJobsHost
}

func msgOf[T tea.Msg](t *testing.T, cmd tea.Cmd) T {
	t.Helper()
	for _, msg := range cmdMsgs(cmd) {
		if m, ok := msg.(T); ok {
			return m
		}
	}
	var zero T
	t.Fatalf("no %T among the messages", zero)
	return zero
}

func TestQuittingTheLastAttachedWindowAsksAboutItsJobsThenQuits(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	jobs := &quitJobsHost{jobs: []shell.JobInfo{{ID: "J1", Command: "npm run dev"}}}
	f.u.com.Workspace = attachedTestWorkspace{f.ws, jobs}
	f.u.features.register(newQuitJobs(uiHost{f.u}, f.u.com, f.u.com.Workspace))
	f.u.dialog.OpenDialog(dialog.NewQuit(f.u.com, "", nil, false))

	_, cmd := f.u.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	_, _ = f.u.Update(msgOf[quitJobsCheckedMsg](t, cmd))
	require.True(t, f.u.dialog.ContainsDialog(dialog.QuitJobsID))
	_, cmd = f.u.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	_, cmd = f.u.Update(msgOf[quitJobsSettledMsg](t, cmd))

	msgOf[tea.QuitMsg](t, cmd)
	require.Equal(t, [][]string{{"J1"}}, jobs.kept)
}
