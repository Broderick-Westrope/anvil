package dialog

import (
	"context"
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

func TestLooksLikeSessionID(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		query string
		want  bool
	}{
		"7 characters":    {query: "3f2b9c1", want: false},
		"8 characters":    {query: "3f2b9c1e", want: true},
		"non-hex":         {query: "3f2b9c1g", want: false},
		"uppercase":       {query: "3F2B9C1E", want: true},
		"with dashes":     {query: "3f2b9c1e-7a4d", want: true},
		"full UUID":       {query: "3f2b9c1e-7a4d-4e1b-9c2f-0123456789ab", want: true},
		"title":           {query: "fix the login", want: false},
		"0 to 9 boundary": {query: "0123456789", want: true},
		"slash":           {query: "3f2b9c1e/", want: false},
		"colon after 9":   {query: "3f2b9c1e:", want: false},
		"backtick":        {query: "3f2b9c1e`", want: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, looksLikeSessionID(tc.query))
		})
	}
}

const (
	otherProjectID = "3f2b9c1e-7a4d-4e1b-9c2f-0123456789ab"
	thisProjectID  = "3f2b9c1e-0000-4e1b-9c2f-0123456789ab"
)

// sessionsIDWorkspace lists this project's sessions for its working
// directory and every project's for "".
type sessionsIDWorkspace struct {
	workspace.Workspace
	project []session.Session
	all     []session.Session
	allErr  error
	// allLists counts the every-project lookups.
	allLists int
}

func (w *sessionsIDWorkspace) WorkingDir() string { return "/work" }

func (w *sessionsIDWorkspace) AgentIsReady() bool { return false }

func (w *sessionsIDWorkspace) ListSessions(_ context.Context, dir string) ([]session.Session, error) {
	if dir != "" {
		return w.project, nil
	}
	w.allLists++
	return w.all, w.allErr
}

func newSessionsIDWorkspace() *sessionsIDWorkspace {
	project := []session.Session{
		{ID: "aaaaaaaa-1111-4111-8111-111111111111", Title: "Unrelated"},
		{ID: "bbbbbbbb-2222-4222-8222-222222222222", Title: "Notes on 3f2b9c1e"},
	}
	other := session.Session{ID: otherProjectID, Title: "Other project", WorkingDir: "/elsewhere"}
	return &sessionsIDWorkspace{project: project, all: append([]session.Session{other}, project...)}
}

func newSessionsIDDialog(t *testing.T, ws *sessionsIDWorkspace) *Session {
	t.Helper()
	sty := styles.TokyoNight()
	s, err := NewSessions(&common.Common{Styles: &sty, Workspace: ws}, "")
	require.NoError(t, err)
	s.list.SetSize(60, 10)
	return s
}

// typeIDFilter types text into the filter, running the commands it returns
// and feeding the dialog the sessions they load.
func typeIDFilter(t *testing.T, s *Session, text string) {
	t.Helper()
	for _, r := range text {
		action := s.HandleMsg(tea.KeyPressMsg{Code: r, Text: string(r)})
		if a, ok := action.(ActionCmd); ok {
			for _, msg := range runCmd(a.Cmd) {
				if loaded, ok := msg.(allSessionsLoadedMsg); ok {
					s.HandleMsg(loaded)
				}
			}
		}
	}
}

// runCmd runs cmd and the commands of any batch it returns.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var msgs []tea.Msg
	for _, c := range batch {
		msgs = append(msgs, runCmd(c)...)
	}
	return msgs
}

func listedIDs(s *Session) []string {
	var ids []string
	for _, item := range s.list.FilteredItems() {
		ids = append(ids, item.(*SessionItem).ID())
	}
	return ids
}

func TestSessionsIDFilterListsEveryProjectsIDMatchFirst(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	s := newSessionsIDDialog(t, ws)
	typeIDFilter(t, s, "3F2B9C1E")

	require.Equal(t, []string{otherProjectID, "bbbbbbbb-2222-4222-8222-222222222222"}, listedIDs(s),
		"the other project's ID match comes first, then the title match")
	require.Equal(t, 1, ws.allLists, "every project's sessions load once")
	require.Equal(t, ActionSelectSession{Session: ws.all[0]}, s.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter}))
}

func TestSessionsIDFilterMatchesThisProjectBeforeEveryProjectLoads(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	ws.project = append(ws.project, session.Session{ID: thisProjectID, Title: "This project"})
	s := newSessionsIDDialog(t, ws)
	typeFilter(s, "3f2b9c1e")

	require.Equal(t, []string{thisProjectID, "bbbbbbbb-2222-4222-8222-222222222222"}, listedIDs(s),
		"an ID match is listed once, ahead of the title matches")
	require.Equal(t, 0, ws.allLists, "the lookup runs in a command")
}

func TestSessionsShortFilterMatchesTitlesOnly(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	s := newSessionsIDDialog(t, ws)
	typeIDFilter(t, s, "3f2b9c1")

	require.Equal(t, []string{"bbbbbbbb-2222-4222-8222-222222222222"}, listedIDs(s))
	require.Equal(t, 0, ws.allLists)
}

func TestSessionsIDFilterReportsALoadError(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	s := newSessionsIDDialog(t, ws)

	action := s.HandleMsg(allSessionsLoadedMsg{err: errors.New("db closed")})

	a, ok := action.(ActionCmd)
	require.True(t, ok)
	require.Equal(t, util.NewErrorMsg(errors.New("db closed")), a.Cmd())
	require.Nil(t, s.allSessions, "a failed load is retried on the next keystroke")
}

func TestSessionsIDLoadLeavesADeletePromptsRowAlone(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	s := newSessionsIDDialog(t, ws)
	typeFilter(s, "3f2b9c1e")
	s.HandleMsg(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.Equal(t, sessionsModeDeleting, s.sessionsMode)

	s.HandleMsg(allSessionsLoadedMsg{sessions: ws.all})

	require.Equal(t, []string{"bbbbbbbb-2222-4222-8222-222222222222"}, listedIDs(s))
	require.Equal(t, ws.all, s.allSessions)
}

func TestSessionsDeletingAnIDMatchForgetsIt(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	s := newSessionsIDDialog(t, ws)
	typeIDFilter(t, s, "3f2b9c1e")
	require.Equal(t, otherProjectID, s.selectedSessionItem().ID())

	s.HandleMsg(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	s.HandleMsg(tea.KeyPressMsg{Code: 'y', Text: "y"})

	require.Equal(t, []string{"bbbbbbbb-2222-4222-8222-222222222222"}, listedIDs(s))
	require.Len(t, s.allSessions, 2)
}

func TestSessionsRenamingAnIDMatchKeepsItFirst(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	s := newSessionsIDDialog(t, ws)
	typeIDFilter(t, s, "3f2b9c1e")
	s.updateSession(session.Session{ID: otherProjectID, Title: "Renamed"})
	s.setItems(sessionsModeNormal)

	require.Equal(t, "Renamed", s.selectedSessionItem().Title)
}

func TestSessionsIDFilterLoadsEveryProjectOnlyOnce(t *testing.T) {
	t.Parallel()

	ws := newSessionsIDWorkspace()
	s := newSessionsIDDialog(t, ws)
	typeIDFilter(t, s, "3f2b9c1e-7a4d")

	require.Equal(t, 1, ws.allLists)
	require.Equal(t, []string{otherProjectID}, listedIDs(s))
}
