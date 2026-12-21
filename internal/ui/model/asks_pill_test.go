package model

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

var ctrlT = tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}

func newAskingChiefUI(t *testing.T, chief string, asks ...session.LeadQuestion) *UI {
	t.Helper()
	u, f := newChiefUI(t, "")
	ws := f.ws.(chiefUIWorkspace)
	ws.leads.chief = chief
	ws.leads.asks = asks
	u.Update(f.load()())
	u.updateLayoutAndSize()
	u.renderPills()
	return u
}

func pillsText(u *UI) string {
	u.renderPills()
	return ansi.Strip(u.pillsView)
}

func TestTheChiefWindowShowsItsAsksAsAPill(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		asks []session.LeadQuestion
		want string
	}{
		"one ask": {
			asks: []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?\n\nIt's on v0.1.0.")},
			want: "1 ask · q41 Point ferry at v0.1.1?",
		},
		"several asks show the oldest": {
			asks: []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?"), chiefAsk(42, "Tag v0.1.1?")},
			want: "2 asks · q41 Point ferry at v0.1.1?",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newAskingChiefUI(t, "sess-1", tc.asks...)

			view := pillsText(u)

			require.Contains(t, view, tc.want)
			require.NotContains(t, view, "It's on", "only the first line shows")
		})
	}
}

func TestTheAsksPillTruncatesALongAsk(t *testing.T) {
	t.Parallel()
	long := "Move every tally release branch onto the new ferry pipeline before Friday?"
	u := newAskingChiefUI(t, "sess-1", chiefAsk(41, long))

	view := pillsText(u)

	require.Contains(t, view, "1 ask · q41 Move every tally")
	require.Contains(t, view, "…")
	require.NotContains(t, view, "before Friday?")
}

func TestAnAskLineFitsItsWidth(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		body string
		want string
	}{
		"exactly the width": {
			body: "Move the tally docs onto ferry today",
			want: "q41 Move the tally docs onto ferry today",
		},
		"one column over": {
			body: "Move the tally docs onto ferry today?",
			want: "q41 Move the tally docs onto ferry tod…",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, askLine(chiefAsk(41, tc.body), 40))
		})
	}
}

func TestOnlyTheChiefsOwnSessionShowsItsAsks(t *testing.T) {
	t.Parallel()
	u := newAskingChiefUI(t, "another-chief", chiefAsk(41, "Point ferry at v0.1.1?"))

	require.NotContains(t, pillsText(u), "ask")
	require.Zero(t, u.pillsAreaHeight())
}

func TestCtrlTListsEveryOpenAsk(t *testing.T) {
	t.Parallel()
	u := newAskingChiefUI(t, "sess-1", chiefAsk(41, "Point ferry at v0.1.1?\nmore"), chiefAsk(42, "Tag v0.1.1?"))
	require.NotContains(t, pillsText(u), "q42")

	u.Update(ctrlT)

	view := pillsText(u)
	require.Contains(t, view, "q41 Point ferry at v0.1.1?")
	require.Contains(t, view, "q42 Tag v0.1.1?")
	require.NotContains(t, view, "more")
	require.Equal(t, pillHeightWithBorder+2, u.pillsAreaHeight())
}

func TestTheAsksSectionSitsBetweenTheTodosAndTheQueue(t *testing.T) {
	t.Parallel()
	u := newAskingChiefUI(t, "sess-1", chiefAsk(41, "Point ferry at v0.1.1?"))
	u.session.Todos = []session.Todo{{Content: "Write the notes", Status: session.TodoStatusPending}}
	u.promptQueue = 1
	u.Update(ctrlT)
	require.Equal(t, pillSectionTodos, u.effectiveFocusedSection())

	u.switchPillSection(1)
	require.Equal(t, pillSectionAsks, u.effectiveFocusedSection())
	require.Contains(t, pillsText(u), "q41 Point ferry at v0.1.1?")
	require.NotContains(t, pillsText(u), "Write the notes")

	u.switchPillSection(1)
	require.Equal(t, pillSectionQueue, u.effectiveFocusedSection())
	u.switchPillSection(1)
	require.Equal(t, pillSectionQueue, u.effectiveFocusedSection(), "the queue is the last section")

	u.switchPillSection(-1)
	require.Equal(t, pillSectionAsks, u.effectiveFocusedSection())
	u.switchPillSection(-1)
	require.Equal(t, pillSectionTodos, u.effectiveFocusedSection())
	u.switchPillSection(-1)
	require.Equal(t, pillSectionTodos, u.effectiveFocusedSection(), "the todos are the first section")
}

func TestTheAsksPillSitsBesideTheTodoPill(t *testing.T) {
	t.Parallel()
	u := newAskingChiefUI(t, "sess-1", chiefAsk(41, "Point ferry at v0.1.1?"))
	u.session.Todos = []session.Todo{{Content: "Write the notes", Status: session.TodoStatusInProgress}}

	var row string
	for line := range strings.SplitSeq(pillsText(u), "\n") {
		if strings.Contains(line, "Today") {
			row = line
		}
	}

	require.Contains(t, row, "1 ask · q41")
	require.Less(t, strings.Index(row, "Today"), strings.Index(row, "1 ask"))
}

func TestAnExpandedPillsPanelOffersSectionSwitchingWithAsks(t *testing.T) {
	t.Parallel()
	u := newAskingChiefUI(t, "sess-1", chiefAsk(41, "Point ferry at v0.1.1?"))
	u.session.Todos = []session.Todo{{Content: "Write the notes", Status: session.TodoStatusPending}}
	u.focus = uiFocusMain
	u.Update(ctrlT)

	require.Contains(t, helpDescs(u.FullHelp()...), "switch section")
}

func TestTheChiefWindowsTodoPillReadsTodayWithNoSpinner(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief       string
		wantLabel   string
		wantSpinner bool
	}{
		"the chief's window": {chief: "sess-1", wantLabel: "Today 0/1"},
		"another window":     {chief: "chief-elsewhere", wantLabel: "To-Do 0/1", wantSpinner: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newAskingChiefUI(t, tc.chief)
			u.session.Todos = []session.Todo{{Content: "Land tally#412", Status: session.TodoStatusInProgress, ActiveForm: "Review tally#412"}}
			u.updateLayoutAndSize()
			u.todoIsSpinning = true
			spinner := ansi.Strip(u.todoSpinner.View())

			var row string
			for line := range strings.SplitSeq(pillsText(u), "\n") {
				if strings.Contains(line, "0/1") {
					row = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "│"))
				}
			}

			require.Contains(t, row, tc.wantLabel+"  Review tally#412")
			require.Equal(t, tc.wantSpinner, strings.HasPrefix(row, spinner+" "), row)
		})
	}
}

func TestTheChiefWindowsExpandedTodayListHasNoSpinner(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief       string
		wantSpinner bool
	}{
		"the chief's window": {chief: "sess-1"},
		"another window":     {chief: "chief-elsewhere", wantSpinner: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u := newAskingChiefUI(t, tc.chief)
			u.session.Todos = []session.Todo{{Content: "Land tally#412", Status: session.TodoStatusInProgress, ActiveForm: "Review tally#412"}}
			u.focus = uiFocusMain
			u.Update(ctrlT)
			u.todoIsSpinning = true
			spinner := ansi.Strip(u.todoSpinner.View())

			var item string
			for line := range strings.SplitSeq(pillsText(u), "\n") {
				if strings.Contains(line, "Review tally#412") && !strings.Contains(line, "0/1") {
					item = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "│"))
				}
			}

			require.NotEmpty(t, item)
			require.Equal(t, tc.wantSpinner, strings.HasPrefix(item, spinner+" "), item)
			require.Equal(t, !tc.wantSpinner, strings.HasPrefix(item, styles.SpinnerIcon+" "), item)
		})
	}
}
