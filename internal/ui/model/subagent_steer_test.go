package model

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

type steerSent struct {
	child, text string
	interrupt   bool
}

type steerTestWorkspace struct {
	running      map[string]bool
	queued       map[string][]agent.PendingSteer
	sent         []steerSent
	cancels      []string
	steerErr     error
	returned     []agent.SubagentSteersReturned
	refuseCancel bool
	// chief is the chief session in a chief window.
	chief   string
	answers []answerSent
}

type answerSent struct {
	id   int64
	text string
}

func (w *steerTestWorkspace) AgentTakeReturnedSteers(rootSessionID string) []agent.SubagentSteersReturned {
	var taken, kept []agent.SubagentSteersReturned
	for _, r := range w.returned {
		if r.RootSessionID == rootSessionID {
			taken = append(taken, r)
		} else {
			kept = append(kept, r)
		}
	}
	w.returned = kept
	return taken
}

func (w *steerTestWorkspace) AgentSteerSubagent(child, text string, interrupt bool) error {
	if w.steerErr != nil {
		return w.steerErr
	}
	w.sent = append(w.sent, steerSent{child, text, interrupt})
	return nil
}

func (w *steerTestWorkspace) AgentCancelSubagent(child string) bool {
	if w.refuseCancel {
		return false
	}
	w.cancels = append(w.cancels, child)
	return w.running[child]
}

func (w *steerTestWorkspace) AgentSubagentRunning(child string) bool { return w.running[child] }

func (w *steerTestWorkspace) ParseAgentToolSessionID(id string) (string, string, bool) {
	msg, call, ok := strings.Cut(id, "$$")
	return msg, call, ok
}

func (w *steerTestWorkspace) AgentSubagentQueuedMessages(child string) []agent.PendingSteer {
	return w.queued[child]
}

func (w *steerTestWorkspace) AgentRemoveSubagentSteer(child, id string) error {
	_, err := w.AgentTakeBackSubagentSteer(child, id)
	return err
}

func (w *steerTestWorkspace) AgentTakeBackSubagentSteer(child, id string) (string, error) {
	i := slices.IndexFunc(w.queued[child], func(s agent.PendingSteer) bool { return s.ID == id })
	switch {
	case i < 0:
		return "", agent.ErrSteerDelivered
	case w.queued[child][i].From != agent.SteerFromUser:
		return "", agent.ErrSteerReadOnly
	}
	text := w.queued[child][i].Text
	w.queued[child] = slices.Delete(w.queued[child], i, i+1)
	return text, nil
}

func (w *steerTestWorkspace) ChiefSessionID() string { return w.chief }

// AnswerLeadQuestion records the answer, sent at 500 plus its position.
func (w *steerTestWorkspace) AnswerLeadQuestion(_ context.Context, id int64, text string) (int64, error) {
	w.answers = append(w.answers, answerSent{id, text})
	return int64(500 + len(w.answers)), nil
}

// steerTestHost is the fake host with what the composer adds.
type steerTestHost struct {
	*fakeHost
	f         *subagentSteer
	viewed    viewedSubagent
	submitted []agent.QueuedInput
	laidOut   int
	// leads are the rows the Leads feature last loaded.
	leads []session.ChiefLead
	// submitErr fails a submit with that reason once it runs, and
	// unconsumed refuses it at once.
	submitErr  string
	unconsumed bool
}

func (h *steerTestHost) ChiefLead(id string) (workspace.ChiefLead, bool) {
	rows := leadRows(h.leads...)
	i := slices.IndexFunc(rows, func(l workspace.ChiefLead) bool { return l.SessionID == id })
	if i < 0 {
		return workspace.ChiefLead{}, false
	}
	return rows[i], true
}

func (h *steerTestHost) ViewedSubagent() viewedSubagent { return h.viewed }

func (h *steerTestHost) SubmitInputOr(input agent.QueuedInput, failed func(reason string) tea.Msg) (tea.Cmd, bool) {
	switch {
	case h.unconsumed:
		return nil, false
	case h.submitErr != "":
		return func() tea.Msg { return failed(h.submitErr) }, true
	}
	h.submitted = append(h.submitted, input)
	return nil, true
}

func (h *steerTestHost) LaidOutFooterLines() int { return h.laidOut }

func (h *steerTestHost) Relayout() {
	h.fakeHost.Relayout()
	h.laidOut = 0
	if v := h.f.DrillInFooter(); v != nil {
		h.laidOut = v.Lines()
	}
}

type steerFixture struct {
	f    *subagentSteer
	host *steerTestHost
	ws   *steerTestWorkspace
}

func newSteerFixture(t *testing.T) *steerFixture {
	t.Helper()
	ws := &steerTestWorkspace{running: map[string]bool{"msg$$child": true}, queued: map[string][]agent.PendingSteer{}}
	host := &steerTestHost{
		fakeHost: &fakeHost{session: &session.Session{ID: "root"}, overlay: dialog.NewOverlay(), keyMap: DefaultKeyMap(), viewedChild: "msg$$child"},
		viewed:   viewedSubagent{label: "Fixer: Add rollback", width: 80},
	}
	host.f = newSubagentSteer(host, common.DefaultCommon(nil), ws)
	return &steerFixture{f: host.f, host: host, ws: ws}
}

// footer renders the footer at width, without styles.
func (s *steerFixture) footer(width int) string {
	return ansi.Strip(s.f.DrillInFooter().Render(width))
}

func (s *steerFixture) press(keys ...tea.KeyPressMsg) ([]util.InfoMsg, bool) {
	var infos []util.InfoMsg
	claimed := true
	for _, k := range keys {
		cmd, ok := s.f.PreemptInput(k)
		claimed = claimed && ok
		for _, msg := range cmdMsgs(cmd) {
			if info, ok := msg.(util.InfoMsg); ok {
				infos = append(infos, info)
			}
		}
	}
	return infos, claimed
}

var (
	tabKey       = tea.KeyPressMsg{Code: tea.KeyTab}
	steerEnter   = tea.KeyPressMsg{Code: tea.KeyEnter}
	escKey       = tea.KeyPressMsg{Code: tea.KeyEscape}
	interruptKey = tea.KeyPressMsg{Code: 'i', Mod: tea.ModAlt}
)

func TestSteerIgnoresKeysOutsideASubagentView(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.host.viewedChild = ""

	_, claimed := s.press(tabKey)
	require.False(t, claimed)
	_, claimed = s.press(escKey)
	require.False(t, claimed)
	require.Nil(t, s.f.DrillInFooter())
}

func TestSteerSendsTypedTextOnEnter(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	s.press(tabKey)
	s.press(typeKeys("use v2")...)
	infos, _ := s.press(steerEnter)

	require.Equal(t, []steerSent{{"msg$$child", "use v2", false}}, s.ws.sent)
	require.Empty(t, s.f.input.Value())
	require.NotEmpty(t, infos)
}

func TestInterruptKeyArmsTheModeAndEnterSendsWithIt(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.host.viewed.tool = "Bash"

	s.press(tabKey)
	s.press(typeKeys("stop")...)
	s.press(interruptKey)
	require.Empty(t, s.ws.sent, "alt+i only changes the mode")
	require.Contains(t, s.footer(120), "cuts off the running Bash call")

	s.press(steerEnter)
	require.Equal(t, []steerSent{{"msg$$child", "stop", true}}, s.ws.sent)
	require.Contains(t, s.footer(120), "arrives at its next step", "the badge returns to next step")
}

func TestInterruptKeyCyclesBackToNextStep(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	s.press(tabKey)
	s.press(interruptKey, interruptKey)
	s.press(typeKeys("later")...)
	s.press(steerEnter)
	require.Equal(t, []steerSent{{"msg$$child", "later", false}}, s.ws.sent)
}

func TestNewlineKeyAddsALineAndTheFooterGrows(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.press(tabKey)
	s.press(typeKeys("one")...)
	before := s.f.DrillInFooter().Lines()

	s.press(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	s.press(typeKeys("two")...)
	require.Equal(t, before+1, s.f.DrillInFooter().Lines())

	s.press(steerEnter)
	require.Equal(t, []steerSent{{"msg$$child", "one\ntwo", false}}, s.ws.sent)
}

func TestInputGrowsToFiveLines(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.press(tabKey)
	base := s.f.DrillInFooter().Lines()
	for range 8 {
		s.press(typeKeys("x")...)
		s.press(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	}
	require.Equal(t, base+subagentSteerMaxInputLines-1, s.f.DrillInFooter().Lines())
}

func TestFooterRelayoutsOnlyWhenItsHeightChanges(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.f.Observe(nil)
	s.press(tabKey)
	start := s.host.relayouts

	s.press(typeKeys("abc")...)
	require.Equal(t, start, s.host.relayouts, "typing on one line keeps the height")

	s.press(tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	require.Equal(t, start+1, s.host.relayouts)
	require.Equal(t, s.f.DrillInFooter().Lines(), s.host.laidOut)

	s.ws.queued["msg$$child"] = []agent.PendingSteer{{ID: "s1", Text: "queued", From: agent.SteerFromUser}}
	s.f.Observe(nil)
	require.Equal(t, start+2, s.host.relayouts, "a queued row arriving grows the footer")
}

func TestAddressLineSaysWhoAndWhatItsDoing(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	now := time.Unix(10_000, 0)
	s.f.now = func() time.Time { return now }
	s.host.viewed.startedAt = now.Add(-(4*time.Minute + 12*time.Second))
	s.host.viewed.tool = "Bash"

	first, _, _ := strings.Cut(s.footer(120), "\n")
	require.Contains(t, first, "Message")
	require.Contains(t, first, "fixer")
	require.Contains(t, first, "Add rollback")
	require.Contains(t, first, "● running 4m12s · on Bash")
	require.LessOrEqual(t, ansi.StringWidth(first), 120)

	s.ws.running["msg$$child"] = false
	first, _, _ = strings.Cut(s.footer(120), "\n")
	require.Contains(t, first, "○ stopped")
}

func TestFooterLinesFitTheWidth(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.host.viewed.label = "Fixer: " + strings.Repeat("long title ", 20)
	s.press(tabKey)
	for _, line := range strings.Split(s.footer(80), "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), 80)
	}
	require.Len(t, strings.Split(s.footer(80), "\n"), s.f.DrillInFooter().Lines())
}

func TestRejectedSteerKeepsTheTextAndSaysWhy(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.steerErr = errors.New("subagent is no longer accepting messages")

	s.press(tabKey)
	s.press(typeKeys("late")...)
	infos, _ := s.press(steerEnter)

	require.Equal(t, "late", s.f.input.Value())
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "no longer accepting messages")
}

func TestEscCancelsTheViewedSubagent(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	_, claimed := s.press(escKey)
	require.True(t, claimed)
	require.Equal(t, []string{"msg$$child"}, s.ws.cancels)
}

func TestEscOnAFinishedSubagentDoesNotCancelTheRun(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.running["msg$$child"] = false

	_, claimed := s.press(escKey)
	require.True(t, claimed, "Esc is swallowed so it can't cancel the main run")
	require.Empty(t, s.ws.cancels)
}

func TestFinishedSubagentKeepsTheEditorDisabledWithAHint(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.running["msg$$child"] = false

	_, claimed := s.press(tabKey)
	require.False(t, claimed)
	require.Contains(t, s.footer(80), "Its parent resumes it")
}

func TestReturnedSteersComeBackToTheMainEditor(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	s.ws.returned = []agent.SubagentSteersReturned{
		{RootSessionID: "root", SessionID: "msg$$child", Steers: []string{"first", "second"}, Reason: "It failed."},
		{RootSessionID: "other-root", SessionID: "msg$$elsewhere", Steers: []string{"not here"}, Reason: "It failed."},
	}

	// Any message picks them up, so a dropped nudge can't lose them.
	msgs := cmdMsgs(s.f.Observe(spinnerTickMsgForTest{}))
	require.Len(t, msgs, 1)
	require.Contains(t, msgs[0].(util.InfoMsg).Msg, "It failed.")
	require.Equal(t, []string{"first\n\nsecond"}, s.host.restored)
	require.Nil(t, s.f.Observe(spinnerTickMsgForTest{}), "taken only once")

	_, handled := s.f.HandleMsg(pubsub.Event[agent.SubagentSteersReturned]{Type: pubsub.CreatedEvent})
	require.True(t, handled, "the nudge itself is claimed")
}

type spinnerTickMsgForTest struct{}

func TestPasteGoesToTheFocusedSteerInput(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	_, claimed := s.f.PreemptInput(tea.PasteMsg{Content: "pasted"})
	require.False(t, claimed, "an unfocused input leaves paste to the editor")

	s.press(tabKey)
	_, claimed = s.f.PreemptInput(tea.PasteMsg{Content: "pasted"})
	require.True(t, claimed)
	require.Equal(t, "pasted", s.f.input.Value())
}

func TestFooterHelpReadsCleanly(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	require.Contains(t, s.footer(200), "tab message • esc cancel fixer")

	s.press(tabKey)
	require.Contains(t, s.footer(200), "enter send • alt+i interrupt • ctrl+j newline • tab chat • esc leave")

	s.press(interruptKey)
	require.Contains(t, s.footer(200), "enter interrupt • alt+i next step")
}

func TestEscInAFocusedInputLeavesItBeforeCancelling(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	s.press(tabKey)
	s.press(typeKeys("half a thought")...)
	_, claimed := s.press(escKey)
	require.True(t, claimed)
	require.Empty(t, s.ws.cancels, "the first Esc only leaves the input")
	require.False(t, s.f.input.Focused())
	require.Equal(t, "half a thought", s.f.input.Value())

	s.press(escKey)
	require.Equal(t, []string{"msg$$child"}, s.ws.cancels)
}

func TestEscOnAFinishingSubagentSaysSo(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.refuseCancel = true

	infos, _ := s.press(escKey)
	require.Len(t, infos, 1)
	require.Contains(t, infos[0].Msg, "already returning its result")
}

func TestFooterRenderingChangesNoState(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.press(tabKey)
	s.press(typeKeys("draft")...)

	s.host.viewedChild = "msg$$other"
	s.f.DrillInFooter().Render(80)
	require.Equal(t, "msg$$child", s.f.child, "only input and messages switch subagents")
	require.True(t, s.f.input.Focused())
}

func TestChildrenWithoutATaskCallGetNoFooterAndKeepEsc(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.host.viewedChild = "3f2a0c1e-child-uuid"

	require.Nil(t, s.f.DrillInFooter())
	_, claimed := s.press(escKey)
	require.False(t, claimed)
}

func TestPasteIntoAStoppedSubagentsInputIsRefused(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.press(tabKey)
	s.ws.running["msg$$child"] = false

	_, claimed := s.f.PreemptInput(tea.PasteMsg{Content: "late"})
	require.False(t, claimed)
	require.Empty(t, s.f.input.Value())
}

func TestRenderingLeavesTheLiveInputsWidthAlone(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.f.Observe(tea.WindowSizeMsg{Width: 100, Height: 40})
	width := s.f.input.Width()

	s.f.DrillInFooter().Render(37)
	require.Equal(t, width, s.f.input.Width())
}

func TestFooterInputLineDropsPaddingWithoutAnEllipsis(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.f.Observe(tea.WindowSizeMsg{Width: 200, Height: 40})

	s.press(tabKey)
	lines := strings.Split(s.footer(60), "\n")
	require.NotContains(t, lines[1], "…")
}

func TestDraftsFollowTheirSubagent(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.press(tabKey)
	s.press(typeKeys("for child")...)

	s.host.viewedChild = "msg$$other"
	s.f.Observe(nil)
	require.Empty(t, s.f.input.Value())

	s.host.viewedChild = "msg$$child"
	s.f.Observe(nil)
	require.Equal(t, "for child", s.f.input.Value())
}

func TestFeaturesFindTheDrillInFooter(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	var fs features
	fs.register(s.f)
	require.NotNil(t, fs.drillInFooter())
	fs.layoutFooter()
	require.Equal(t, s.f.DrillInFooter().Lines(), fs.drillInFooterLines())

	s.host.viewedChild = ""
	require.Nil(t, fs.drillInFooter())
	fs.layoutFooter()
	require.Zero(t, fs.drillInFooterLines())
}

var ctrlXKey = tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl}

func TestComposerLetsTheLeadsKeyThrough(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)

	_, claimed := s.press(ctrlXKey)
	require.False(t, claimed, "unfocused")

	s.press(tabKey)
	_, claimed = s.press(ctrlXKey)
	require.False(t, claimed, "focused")
	require.Empty(t, s.f.input.Value())
	require.True(t, s.f.input.Focused())
}

// leadsKeyFeature claims the Leads key, as the Leads panel does.
type leadsKeyFeature struct {
	fakeFeature
	km  KeyMap
	got int
}

func (f *leadsKeyFeature) HandleKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if key.Matches(msg, f.km.Leads) {
		f.got++
		return nil, true
	}
	return nil, false
}

func TestLeadsKeyReachesItsFeatureFromADrilledInSubagent(t *testing.T) {
	t.Parallel()
	u, _ := newSubagentUI(t)
	leads := &leadsKeyFeature{km: u.keyMap}
	u.features.register(leads)
	u.updateLayoutAndSize()
	u.Update(util.AgentDrillInMsg{SessionID: "m1$$c1", Label: "Lead: Fix the env leak"})

	u.Update(ctrlXKey)
	require.Equal(t, 1, leads.got, "composer unfocused")

	u.Update(tabKey)
	u.Update(ctrlXKey)
	require.Equal(t, 2, leads.got, "composer focused")
}

// inputWidth is the width of the footer's input line, padding included.
func (s *steerFixture) inputWidth() int {
	return ansi.StringWidth(strings.Split(s.footer(300), "\n")[1])
}

func TestInputFollowsTheMainAreasWidth(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.f.Observe(nil)
	require.Equal(t, 80, s.inputWidth())

	s.host.viewed.width = 50
	s.f.Observe(nil)
	require.Equal(t, 50, s.inputWidth())
}

func TestBeforeTheFirstLayoutTheInputTakesTheWindowsWidth(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.host.viewed.width = 0

	s.f.Observe(tea.WindowSizeMsg{Width: 100, Height: 40})
	require.Equal(t, 100, s.inputWidth())

	s.f.Observe(nil)
	require.Equal(t, 100, s.inputWidth(), "only a resize sets it")
}
