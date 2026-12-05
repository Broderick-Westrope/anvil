package model

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// openSubagent drills into a read-only session, such as a subagent's.
func (f *uiFixture) openSubagent() {
	f.u.drillStack = append(f.u.drillStack, drillInEntry{sessionID: "child", chat: NewChat(f.u.com)})
	f.u.updateLayoutAndSize()
}

func TestBranchingIsOnlyForTheUsersRootChat(t *testing.T) {
	t.Parallel()

	tests := map[string]func(f *uiFixture){
		"a subagent's session":               func(f *uiFixture) { f.u.session.ParentSessionID = "parent" },
		"a drill-in over the user's session": (*uiFixture).openSubagent,
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newUIFixture(t)
			setup(f)
			infos := f.run(f.u.branchFromSelectedMessage())
			require.Equal(t, []util.InfoMsg{{Type: util.InfoTypeWarn, Msg: "Branching is only available in the root chat."}}, infos)
		})
	}
}

func TestOpeningASubagentLeavesThePromptHistoryAlone(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	_, cmd := f.u.Update(util.AgentDrillInMsg{SessionID: "msg$$agent1", Label: "explorer"})
	f.run(cmd)

	require.Len(t, f.u.drillStack, 1)
	require.Empty(t, f.ws.historyFor)
}

func TestAHistoryLoadForAnotherSessionIsIgnored(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	user := message.Message{ID: "u", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "from elsewhere"}}}
	f.u.Update(promptHistoryLoadedMsg{messages: []message.Message{user}, sessionID: "sess-2"})
	require.Empty(t, f.u.promptHistory.messages, "the editor sends to sess-1, so sess-2's history doesn't apply")

	f.u.Update(promptHistoryLoadedMsg{messages: []message.Message{user}, sessionID: "sess-1"})
	require.Len(t, f.u.promptHistory.messages, 1)
}

func TestTheTodoSpinnerFollowsOnlyTheUsersSession(t *testing.T) {
	t.Parallel()

	working := []session.Todo{{Content: "a", Status: session.TodoStatusInProgress}}
	waiting := []session.Todo{{Content: "a", Status: session.TodoStatusPending}}
	tests := map[string]struct {
		todos []session.Todo
		busy  map[string]bool
		want  bool
	}{
		"the user's session works on a todo":            {todos: working, busy: map[string]bool{"sess-1": true}, want: true},
		"the user's session works with none":            {todos: waiting, busy: map[string]bool{"sess-1": true}},
		"only another session works on the user's todo": {todos: working, busy: map[string]bool{"sess-2": true}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newUIFixture(t)
			f.u.session.Todos = tc.todos
			f.ws.busy = tc.busy
			user := message.Message{ID: "u-1", SessionID: "sess-1", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "go"}}}
			_, _ = f.u.Update(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: user})

			require.Equal(t, tc.want, f.u.todoIsSpinning)
		})
	}
}

func TestTheReturnToBranchHintNeedsAPendingBranchAndAnIdleUserSession(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		pending bool
		busy    map[string]bool
		want    bool
	}{
		"no pending branch":                          {},
		"a pending branch":                           {pending: true, want: true},
		"a pending branch, another session works":    {pending: true, busy: map[string]bool{"sess-2": true}, want: true},
		"a pending branch, the user's session works": {pending: true, busy: map[string]bool{"sess-1": true}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newUIFixture(t)
			f.u.focus = uiFocusEditor
			f.ws.busy = tc.busy
			if tc.pending {
				f.u.pendingBranch = &branchReturnSnapshot{sessionID: "sess-1", leafID: "old"}
			}
			const hint = "return to previous branch"
			require.Equal(t, tc.want, strings.Contains(fmt.Sprint(f.u.ShortHelp()), hint))
			require.Equal(t, tc.want, strings.Contains(fmt.Sprint(f.u.FullHelp()), hint))
		})
	}
}

// todosInFlight are todos with work left, so the pills have something to
// show.
var todosInFlight = []session.Todo{
	{Content: "a", Status: session.TodoStatusInProgress},
	{Content: "b", Status: session.TodoStatusPending},
	{Content: "c", Status: session.TodoStatusPending},
}

func TestThePillsOpenOnlyWhereTheEditorIs(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.session.Todos = todosInFlight
	f.u.togglePillsExpanded()
	require.True(t, f.u.pillsExpanded)
	require.Equal(t, pillSectionTodos, f.u.focusedPillSection)

	f.u.togglePillsExpanded()
	f.openSubagent()
	f.u.togglePillsExpanded()
	require.False(t, f.u.pillsExpanded, "a drill-in has no pills")
}

func TestThePillSectionsSwitchOnlyWhileOpen(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.session.Todos = todosInFlight
	f.u.promptQueue = 2
	f.u.focusedPillSection = pillSectionQueue

	f.u.switchPillSection(-1)
	require.Equal(t, pillSectionQueue, f.u.focusedPillSection, "closed pills don't switch")

	f.u.pillsExpanded = true
	f.u.switchPillSection(-1)
	require.Equal(t, pillSectionTodos, f.u.focusedPillSection)

	f.openSubagent()
	f.u.switchPillSection(1)
	require.Equal(t, pillSectionTodos, f.u.focusedPillSection, "a drill-in has no pills")
}

func TestOpenTodoPillsMakeRoomForEveryTodo(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.session.Todos = todosInFlight
	closed := f.u.pillsAreaHeight()
	require.Positive(t, closed)

	f.u.pillsExpanded = true
	f.u.focusedPillSection = pillSectionTodos
	require.Equal(t, closed+len(todosInFlight), f.u.pillsAreaHeight())
}

func TestASubagentSessionStaysReadOnly(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	_, cmd := f.u.Update(util.AgentDrillInMsg{SessionID: "msg$$agent1", Label: "explorer"})
	f.run(cmd)
	require.Len(t, f.u.drillStack, 1)

	require.Empty(t, f.u.composeTargetID())
	f.u.focus = uiFocusMain
	f.press(tea.KeyPressMsg{Code: tea.KeyTab})
	require.Equal(t, uiFocusMain, f.u.focus)
	require.Equal(t, "sess-1", f.u.currentComposerSignal().sessionID, "the user is still in their own session for job wakes")
}

// Esc and Ctrl+C in a subagent cancel the user's own session, whose turn
// runs the subagent.
func TestEscInASubagentCancelsTheUsersSession(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	_, cmd := f.u.Update(util.AgentDrillInMsg{SessionID: "msg$$agent1", Label: "explorer"})
	f.run(cmd)
	f.ws.busy = map[string]bool{"sess-1": true}
	f.u.focus = uiFocusMain
	f.press(tea.KeyPressMsg{Code: tea.KeyEscape})
	f.press(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Equal(t, []string{"sess-1"}, f.ws.cancelled)
}

func TestBrowsingASubagentKeepsTheUsersSessionOpenWithItsDraft(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.textarea.SetValue("half-written")
	_, cmd := f.u.Update(util.AgentDrillInMsg{SessionID: "msg$$agent1", Label: "explorer"})
	f.run(cmd)

	signal := f.u.currentComposerSignal()
	require.Equal(t, "sess-1", signal.sessionID)
	require.True(t, signal.hasDraft, "job wakes still wait for the user's draft")

	f.u.focus = uiFocusMain
	f.press(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.Empty(t, f.u.drillStack)
	require.Equal(t, "half-written", f.u.textarea.Value(), "the draft is back once the editor is")
}

func TestAStashedDraftDoesntFollowTheUserToAnotherSession(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.textarea.SetValue("for session one")
	_, cmd := f.u.Update(util.AgentDrillInMsg{SessionID: "msg$$agent1", Label: "explorer"})
	f.run(cmd)

	other := session.Session{ID: "sess-other", Title: "other"}
	f.u.clearDrillStack()
	f.u.session = &other
	f.press(tea.KeyPressMsg{Code: tea.KeyEnd})
	require.NotContains(t, f.u.textarea.Value(), "for session one")
}

// Steers a subagent hands back while the user is still in its drill-in go
// to the hidden editor; they're kept after the user's draft on the way out.
func TestTextRestoredWhileDrilledInFollowsTheDraft(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	f.u.textarea.SetValue("mine")
	_, cmd := f.u.Update(util.AgentDrillInMsg{SessionID: "msg$$agent1", Label: "explorer"})
	f.run(cmd)
	uiHost{f.u}.RestoreToComposer("try the other file")

	f.u.focus = uiFocusMain
	f.press(tea.KeyPressMsg{Code: tea.KeyLeft})
	require.Empty(t, f.u.drillStack)
	require.Equal(t, "mine\n\ntry the other file", f.u.textarea.Value())
}

func TestTheEditorTakesItsRoomOnlyOutsideADrillIn(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	require.Equal(t, f.u.textarea.Height()+editorHeightMargin, f.u.generateLayout(120, 40).editor.Dy())

	f.openSubagent()
	require.Zero(t, f.u.generateLayout(120, 40).editor.Dy())
}

func TestThePillsTakeNoRoomWithNothingToShow(t *testing.T) {
	t.Parallel()

	f := newUIFixture(t)
	require.Zero(t, f.u.pillsAreaHeight(), "no todos and nothing queued")

	f.u.promptQueue = 1
	require.Positive(t, f.u.pillsAreaHeight())
}
