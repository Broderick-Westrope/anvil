package model

import (
	"context"
	"errors"
	"testing"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// leadsFake is a chief window's workspace with fixed leads.
type leadsFake struct {
	chief  string
	leads  []session.ChiefLead
	busy   bool
	loads  int
	viewed []string
	// tools are the tools leads are on, by session.
	tools map[string]string
	// errs fail the next loads, one each.
	errs []error
	// running are the subagent sessions running.
	running map[string]bool
	asks    []session.LeadQuestion
	// asksErr fails every asks load.
	asksErr error
}

func (w *leadsFake) ChiefAsks(context.Context, string) ([]session.LeadQuestion, error) {
	if w.asksErr != nil {
		return nil, w.asksErr
	}
	return w.asks, nil
}

func (w *leadsFake) AgentSubagentRunning(id string) bool { return w.running[id] }

func (w *leadsFake) ChiefSessionID() string { return w.chief }

func (w *leadsFake) ChiefLeads(context.Context, string) ([]workspace.ChiefLead, error) {
	w.loads++
	if len(w.errs) > 0 {
		err := w.errs[0]
		w.errs = w.errs[1:]
		return nil, err
	}
	rows := leadRows(w.leads...)
	for i := range rows {
		rows[i].CurrentTool = w.tools[rows[i].SessionID]
	}
	return rows, nil
}

// leadRows are leads as the workspace returns them, working where their
// row says they run.
func leadRows(leads ...session.ChiefLead) []workspace.ChiefLead {
	rows := make([]workspace.ChiefLead, 0, len(leads))
	for _, l := range leads {
		state, since := l.State(l.Running, func(string, int, int64) bool { return false })
		rows = append(rows, workspace.ChiefLead{ChiefLead: l, Display: state, StateSince: since})
	}
	return rows
}

func (w *leadsFake) MarkLeadViewed(_ context.Context, id string) error {
	w.viewed = append(w.viewed, id)
	return nil
}

func (w *leadsFake) AgentIsSessionBusy(string) bool { return w.busy }

// afterMsg is what the fixture's timers deliver at once: the message and
// its delay.
type afterMsg struct {
	d   time.Duration
	msg tea.Msg
}

type leadsFixture struct {
	f    *leadsFeature
	host *fakeHost
	ws   *leadsFake
	now  time.Time
	// resyncs are the resync timers run left unfired.
	resyncs []afterMsg
}

func newLeadsFixture(t *testing.T) *leadsFixture {
	t.Helper()
	ws := &leadsFake{chief: "chief"}
	host := &fakeHost{session: &session.Session{ID: "chief"}, overlay: dialog.NewOverlay()}
	x := &leadsFixture{host: host, ws: ws, now: time.Unix(1000, 0)}
	x.f = newLeadsFeature(host, common.DefaultCommon(nil), ws)
	x.f.now = func() time.Time { return x.now }
	x.f.after = func(d time.Duration, msg tea.Msg) tea.Cmd {
		return func() tea.Msg { return afterMsg{d: d, msg: msg} }
	}
	return x
}

// run runs cmd and offers what it produces to the feature, firing
// timers at once, until nothing is left; tick timers are dropped and resync
// ones kept in x.resyncs. It returns the messages the feature didn't claim,
// such as toasts.
func (x *leadsFixture) run(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	var out []tea.Msg
	queue := cmdMsgs(cmd)
	for len(queue) > 0 {
		msg := queue[0]
		queue = queue[1:]
		if a, ok := msg.(afterMsg); ok {
			if _, tick := a.msg.(leadsTickMsg); tick {
				continue
			}
			if _, resync := a.msg.(leadsResyncMsg); resync {
				x.resyncs = append(x.resyncs, a)
				continue
			}
			msg = a.msg
		}
		next, ok := x.f.HandleMsg(msg)
		if !ok {
			out = append(out, msg)
			continue
		}
		queue = append(queue, cmdMsgs(next)...)
	}
	return out
}

func callEvent(child string, state session.SubagentCallState) pubsub.Event[agent.SubagentCallChanged] {
	return pubsub.Event[agent.SubagentCallChanged]{Payload: agent.SubagentCallChanged{CallID: "c-" + child, SessionID: child, ParentID: "chief", State: state}}
}

func questionEvent() pubsub.Event[agent.LeadQuestionChanged] {
	return pubsub.Event[agent.LeadQuestionChanged]{Payload: agent.LeadQuestionChanged{QuestionID: 1, LeadID: "a", ChiefID: "chief"}}
}

func askingLead(id, title, question string) session.ChiefLead {
	return session.ChiefLead{
		SessionID: id, Handle: id, Title: title, Running: true, LastCallState: session.SubagentCallRunning,
		Questions: []session.LeadQuestion{{ID: 7, Body: question, State: session.QuestionOpen, NotifiedAt: 5}},
	}
}

func runningLead(id, title string) session.ChiefLead {
	return session.ChiefLead{SessionID: id, Handle: id, Title: title, Running: true, LastCallState: session.SubagentCallRunning}
}

func toasts(msgs []tea.Msg) []string {
	var out []string
	for _, m := range msgs {
		if info, ok := m.(util.InfoMsg); ok {
			out = append(out, info.Msg)
		}
	}
	return out
}

func TestLeadsDoNothingOutsideAChiefWindow(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.chief = ""

	require.Nil(t, x.f.Observe(loadSessionMsg{}))
	require.Nil(t, x.f.Observe(callEvent("a", session.SubagentCallCompleted)))
	require.Nil(t, x.f.HeaderChips())
	require.Nil(t, x.f.PaletteEntries())
	_, ok := x.f.HandleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.False(t, ok)
	require.Zero(t, x.ws.loads)
}

func TestLeadsThrottleLoadsOnEvents(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)

	first := x.f.Observe(callEvent("a", session.SubagentCallRunning))
	require.NotNil(t, first, "the first trigger schedules a load")
	require.Equal(t, afterMsg{d: leadsRefreshInterval, msg: leadsRefreshMsg{}}, first())
	require.Nil(t, x.f.Observe(questionEvent()), "later triggers only mark it dirty")
	require.Nil(t, x.f.Observe(pubsub.Event[agent.SessionBusyChanged]{Payload: agent.SessionBusyChanged{SessionID: "chief", Busy: true}}))
	require.Zero(t, x.ws.loads, "nothing loads before the timer")

	load, _ := x.f.HandleMsg(leadsRefreshMsg{})
	require.Nil(t, x.f.Observe(questionEvent()), "a trigger while loading marks it dirty")
	loaded := cmdMsgs(load)
	require.Equal(t, 1, x.ws.loads)

	x.now = x.now.Add(100 * time.Millisecond)
	next, _ := x.f.HandleMsg(loaded[0])
	var again []afterMsg
	for _, m := range cmdMsgs(next) {
		if a, ok := m.(afterMsg); ok {
			if _, refresh := a.msg.(leadsRefreshMsg); refresh {
				again = append(again, a)
			}
		}
	}
	require.Equal(t, []afterMsg{{d: 150 * time.Millisecond, msg: leadsRefreshMsg{}}}, again,
		"a dirty load runs again no sooner than an interval after the last started")
}

func TestLeadsRunNoQueryWithNothingChanging(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	loads := x.ws.loads

	for range 5 {
		x.run(t, func() tea.Msg { return leadsTickMsg{} })
	}

	require.Equal(t, loads, x.ws.loads, "the elapsed tick never queries")
}

func TestLeadsResyncEvery30SecondsWhileALeadWorks(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	require.Equal(t, []afterMsg{{d: 30 * time.Second, msg: leadsResyncMsg{}}}, x.resyncs)

	// Another process ends the lead's call, with no event here.
	x.ws.leads = []session.ChiefLead{{SessionID: "a", Handle: "a", Title: "Fix the leak", LastCallState: session.SubagentCallInterrupted}}
	x.resyncs = nil
	x.run(t, func() tea.Msg { return leadsResyncMsg{} })

	require.Equal(t, 2, x.ws.loads)
	require.Equal(t, leadInterrupted, x.f.views[0].state)
	require.Empty(t, x.resyncs, "no resync once no lead works")
	next, ok := x.f.HandleMsg(leadsResyncMsg{})
	require.True(t, ok)
	require.Nil(t, next, "a resync with no lead working loads nothing")
}

func TestLeadsResyncWhileALeadHasAQuestion(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.busy = true
	asking := askingLead("a", "Fix the leak", "Which branch?")
	asking.Running, asking.LastCallState = false, session.SubagentCallCompleted
	x.ws.leads = []session.ChiefLead{asking}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	require.Equal(t, []afterMsg{{d: 30 * time.Second, msg: leadsResyncMsg{}}}, x.resyncs, "no lead works, but its question waits on the chief")

	// The chief's turn ends and its SessionBusyChanged event is dropped.
	x.ws.busy = false
	x.resyncs = nil
	x.run(t, func() tea.Msg { return leadsResyncMsg{} })

	require.Equal(t, leadNeedsYou, x.f.views[0].state)
}

func TestLeadsIgnoreOtherSessionsEvents(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	other := pubsub.Event[agent.SubagentCallChanged]{Payload: agent.SubagentCallChanged{SessionID: "x", ParentID: "else"}}
	require.Nil(t, x.f.Observe(other))
	require.Nil(t, x.f.Observe(pubsub.Event[agent.LeadQuestionChanged]{Payload: agent.LeadQuestionChanged{ChiefID: "else"}}))
	require.Nil(t, x.f.Observe(pubsub.Event[agent.SessionBusyChanged]{Payload: agent.SessionBusyChanged{SessionID: "a"}}))
	require.Nil(t, x.f.Observe(updated("a", message.Message{ID: "m", Role: message.Assistant})), "a streaming update")
	require.Nil(t, x.f.Observe(created("x", message.Message{ID: "m"})), "a message outside the leads")
	require.NotNil(t, x.f.Observe(created("a", message.Message{ID: "m"})), "a lead's new message")
}

func TestLeadsToastWhenALeadNewlyNeedsTheUser(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{askingLead("a", "Old question", "Ignore me?"), runningLead("b", "Fix the leak")}
	require.Empty(t, toasts(x.run(t, x.f.Observe(loadSessionMsg{}))), "the first load never toasts")

	x.ws.leads = []session.ChiefLead{askingLead("a", "Old question", "Ignore me?"), askingLead("b", "Fix the leak", "Which branch?\nmore detail")}
	got := toasts(x.run(t, x.f.Observe(questionEvent())))

	require.Equal(t, []string{"Needs you: Fix the leak — Which branch?"}, got)
}

func TestLeadsToastWhyAQuestionsWakeWasHeld(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("b", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	held := runningLead("b", "Fix the leak")
	held.Questions = []session.LeadQuestion{{ID: 1, Body: "Which branch?", State: session.QuestionOpen, WakeHeldAt: 5, WakeHeldReason: session.WakeHeldPaused}}
	x.ws.leads = []session.ChiefLead{held}
	got := toasts(x.run(t, x.f.Observe(questionEvent())))

	require.Equal(t, []string{"Needs you: Fix the leak — Which branch? (held: paused queue)"}, got)
}

func TestLeadsCoalesceToastsInOneRefresh(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "A"), runningLead("b", "B"), runningLead("c", "C")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	x.ws.leads = []session.ChiefLead{askingLead("a", "A", "q"), askingLead("b", "B", "q"), askingLead("c", "C", "q")}
	got := toasts(x.run(t, x.f.Observe(questionEvent())))

	require.Equal(t, []string{"3 leads need you"}, got)
}

func TestLeadsToastAFailure(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	x.ws.leads = []session.ChiefLead{{SessionID: "a", Title: "Fix the leak", LastCallState: session.SubagentCallFailed, FinishedAt: 900}}
	got := toasts(x.run(t, x.f.Observe(callEvent("a", session.SubagentCallFailed))))

	require.Equal(t, []string{"Stopped with an error: Fix the leak"}, got)
}

func TestLeadsDontToastAQuestionWhileTheChiefWorks(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	x.ws.busy = true
	x.ws.leads = []session.ChiefLead{askingLead("a", "Fix the leak", "Which branch?")}
	require.Empty(t, toasts(x.run(t, x.f.Observe(questionEvent()))))
	require.Equal(t, []string{"● 1"}, stripAll(x.f.HeaderChips()), "no ? chip while the chief has it")
}

func TestLeadsDontToastTheLeadOnScreen(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	x.host.viewedChild = "a"
	x.run(t, x.f.DrillInChanged(nil))

	x.ws.leads = []session.ChiefLead{{SessionID: "a", Title: "Fix the leak", LastCallState: session.SubagentCallFailed, FinishedAt: 900}}
	require.Empty(t, toasts(x.run(t, x.f.Observe(callEvent("a", session.SubagentCallFailed)))))
}

func stripAll(chips []headerChip) []string {
	out := make([]string, len(chips))
	for i, c := range chips {
		out[i] = ansi.Strip(c.text)
	}
	return out
}

func TestLeadsHeaderChipsFollowTheStateOrder(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{
		{SessionID: "i", LastCallState: session.SubagentCallInterrupted},
		runningLead("w", "W"),
		{SessionID: "d", LastCallState: session.SubagentCallCompleted, FinishedAt: 900},
		{SessionID: "e", LastCallState: session.SubagentCallFailed, FinishedAt: 900},
		askingLead("n", "N", "q"),
		{SessionID: "idle"},
	}

	x.run(t, x.f.Observe(loadSessionMsg{}))

	chips := x.f.HeaderChips()
	require.Equal(t, []string{"? 1", "× 1", "✓ 1", "● 1", "! 1"}, stripAll(chips))
	pinned := make([]bool, len(chips))
	for i, c := range chips {
		pinned[i] = c.pinned
	}
	require.Equal(t, []bool{true, true, false, false, false}, pinned, "only ? and × are pinned")
}

func TestLeadsRecordViewsInTheChiefWindow(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	x.host.viewedChild = "a"
	x.run(t, x.f.DrillInChanged(nil))
	require.Equal(t, []string{"a"}, x.ws.viewed, "opening a lead records it")

	x.run(t, x.f.Observe(callEvent("a", session.SubagentCallCompleted)))
	require.Equal(t, []string{"a", "a"}, x.ws.viewed, "so does its call ending while it's on screen")

	x.host.viewedChild = ""
	x.run(t, x.f.DrillInChanged(nil))
	require.Equal(t, []string{"a", "a", "a"}, x.ws.viewed, "and leaving it")

	x.host.viewedChild = "specialist"
	x.run(t, x.f.DrillInChanged(nil))
	require.Len(t, x.ws.viewed, 3, "a session that isn't a lead isn't recorded")
}

func TestALeadOnScreenIsViewedOnlyWhileTheWindowHasFocus(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	x.host.viewedChild = "a"
	x.run(t, x.f.DrillInChanged(nil))
	require.Equal(t, []string{"a"}, x.ws.viewed)

	x.run(t, x.f.Observe(tea.BlurMsg{}))
	x.ws.leads = []session.ChiefLead{{SessionID: "a", Title: "Fix the leak", LastCallState: session.SubagentCallCompleted, FinishedAt: 900_000, ViewedAt: 800_000}}
	x.run(t, x.f.Observe(callEvent("a", session.SubagentCallCompleted)))
	require.Equal(t, []string{"a"}, x.ws.viewed, "nobody is looking while the window is unfocused")

	x.run(t, x.f.Observe(tea.FocusMsg{}))
	require.Equal(t, []string{"a", "a"}, x.ws.viewed, "its end is seen once the window has focus again")

	x.ws.leads[0].ViewedAt = 901_000
	x.run(t, x.f.Observe(loadSessionMsg{}))
	x.run(t, x.f.Observe(tea.BlurMsg{}))
	x.run(t, x.f.Observe(tea.FocusMsg{}))
	require.Len(t, x.ws.viewed, 2, "nothing new to see")

	x.ws.leads[0].ViewedAt = 800_000
	x.run(t, x.f.Observe(loadSessionMsg{}))
	x.host.viewedChild = ""
	x.run(t, x.f.DrillInChanged(nil))
	x.run(t, x.f.Observe(tea.FocusMsg{}))
	require.Len(t, x.ws.viewed, 3, "only leaving it records it, not focus with no lead on screen")
}

func TestASpecialistUnderALeadKeepsTheLeadViewed(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	x.host.viewedChild = "a"
	x.run(t, x.f.DrillInChanged(nil))

	x.host.drilledChild = "a"
	x.host.viewedChild = "specialist"
	x.run(t, x.f.DrillInChanged(nil))
	x.ws.leads = []session.ChiefLead{{SessionID: "a", Title: "Fix the leak", LastCallState: session.SubagentCallCompleted, FinishedAt: 900}}
	x.run(t, x.f.Observe(callEvent("a", session.SubagentCallCompleted)))

	require.Equal(t, []string{"a", "a"}, x.ws.viewed, "opened, then its call ended while on screen")
	require.Equal(t, leadIdle, x.f.views[0].state, "its end was seen from the specialist")
}

func TestLeadsPanelOpensAndOpensALead(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{askingLead("a", "Fix the leak", "Which branch?"), runningLead("b", "Tidy docs")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	cmd, ok := x.f.HandleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	require.True(t, ok)
	x.run(t, cmd)
	panel, ok := x.host.overlay.Dialog(dialog.LeadsID).(*dialog.Leads)
	require.True(t, ok, "ctrl+x opens the panel")
	require.Equal(t, "a", panel.Selected(), "needs you comes first")

	cmd, ok = x.f.HandleAction(dialog.ActionOpenLead{SessionID: "b", Title: "Tidy docs"})
	require.True(t, ok)
	require.False(t, x.host.overlay.ContainsDialog(dialog.LeadsID))
	require.Equal(t, 1, x.host.drillInsCleared, "any open drill-in closes first")
	require.Equal(t, util.AgentDrillInMsg{SessionID: "b", Label: "Tidy docs"}, cmd())
}

func TestLeadsPaletteEntryTogglesThePanel(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	entries := x.f.PaletteEntries()
	require.Len(t, entries, 1)
	x.host.overlay.OpenDialog(&stubDialog{id: dialog.CommandsID})

	_, ok := x.f.HandleAction(entries[0].Action())

	require.True(t, ok)
	require.False(t, x.host.overlay.ContainsDialog(dialog.CommandsID))
	require.True(t, x.host.overlay.ContainsDialog(dialog.LeadsID))
}

func TestLeadRowsShowHowLongEachLeadHasBeenInItsState(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	asking := askingLead("n", "N", "Which branch?")
	asking.Questions[0].CreatedAt = x.now.Add(-30 * time.Second).UnixMilli()
	x.ws.leads = []session.ChiefLead{
		asking,
		{SessionID: "e", LastCallState: session.SubagentCallFailed, FinishedAt: x.now.Add(-2 * time.Minute).UnixMilli()},
	}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	var status []string
	for _, row := range x.f.rows() {
		status = append(status, row.Status)
	}
	require.Equal(t, []string{"needs you for 30s", "error for 2m"}, status)
}

func TestLeadsHelpListsCtrlXOnlyInAChiefWindow(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	require.Equal(t, []string{"ctrl+x"}, helpKeys(x.f.HelpBindings()))

	x.ws.chief = ""
	require.Empty(t, x.f.HelpBindings())
}

func helpKeys(binds []key.Binding) []string {
	keys := make([]string, 0, len(binds))
	for _, b := range binds {
		keys = append(keys, b.Help().Key)
	}
	return keys
}

func TestAFailedLoadRetriesOnTheResyncAndWarnsOnce(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.ws.errs = []error{errors.New("database is locked"), errors.New("database is locked")}

	first := x.run(t, x.f.Observe(loadSessionMsg{}))
	require.Equal(t, []afterMsg{{d: 30 * time.Second, msg: leadsResyncMsg{}}}, x.resyncs, "a failed first load still retries")
	x.resyncs = nil
	second := x.run(t, func() tea.Msg { return leadsResyncMsg{} })
	require.Len(t, x.resyncs, 1, "and keeps retrying")
	x.resyncs = nil
	x.run(t, func() tea.Msg { return leadsResyncMsg{} })

	require.Equal(t, []string{"Couldn't load the leads; retrying every 30s"}, warnings(append(first, second...)), "one warning for the outage")
	require.Equal(t, 3, x.ws.loads)
	require.Len(t, x.f.views, 1, "the retry loaded them")
}

func warnings(msgs []tea.Msg) []string {
	var out []string
	for _, m := range msgs {
		if info, ok := m.(util.InfoMsg); ok && info.Type == util.InfoTypeWarn {
			out = append(out, info.Msg)
		}
	}
	return out
}

func TestLeadsLoadOnTheirSessionsChanging(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)

	require.Nil(t, x.f.Observe(pubsub.Event[session.Session]{Payload: session.Session{ID: "x", ParentSessionID: "else"}}))
	require.NotNil(t, x.f.Observe(pubsub.Event[session.Session]{Payload: session.Session{ID: "a", ParentSessionID: "chief"}}))
}

func TestLeadsLoadWhenALeadsMessageFinishes(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	x.run(t, x.f.Observe(loadSessionMsg{}))

	finished := message.Message{ID: "m", Role: message.Assistant, Parts: []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn}}}
	require.NotNil(t, x.f.Observe(updated("a", finished)))
}

func TestLeadsRecordAViewOnlyWhenTheLeadOnScreenStops(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak"), runningLead("b", "Tidy docs")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	x.host.viewedChild = "a"
	x.run(t, x.f.DrillInChanged(nil))

	x.run(t, x.f.Observe(callEvent("b", session.SubagentCallCompleted)))
	x.run(t, x.f.Observe(callEvent("a", session.SubagentCallRunning)))

	require.Equal(t, []string{"a"}, x.ws.viewed, "only opening it")
}

func TestLeadsLoadAtOnceOnlyWithNoLoadScheduled(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)

	require.NotNil(t, x.f.Observe(callEvent("a", session.SubagentCallRunning)))
	require.Nil(t, x.f.Observe(loadSessionMsg{}), "the scheduled load covers it")
	require.Zero(t, x.ws.loads)
}

func TestLeadsTickOnceWhileALeadWorks(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.leads = []session.ChiefLead{runningLead("a", "Fix the leak")}
	ticks := func(cmd tea.Cmd) int {
		n := 0
		for _, m := range cmdMsgs(cmd) {
			if a, ok := m.(afterMsg); ok {
				if _, tick := a.msg.(leadsTickMsg); tick {
					n++
				}
			}
		}
		return n
	}
	loadAndCountTicks := func() int {
		load, _ := x.f.HandleMsg(leadsRefreshMsg{})
		next, _ := x.f.HandleMsg(cmdMsgs(load)[0])
		return ticks(next)
	}

	require.Equal(t, 1, loadAndCountTicks(), "the first load starts the tick")
	require.Zero(t, loadAndCountTicks(), "a later load leaves it running")
}

func TestLeadsLogOnlyAViewThatFailedToRecord(t *testing.T) {
	x := newLeadsFixture(t)
	logs := captureLogs(t)

	x.f.HandleMsg(leadViewedMsg{})
	require.NotContains(t, logs.String(), "Failed to record a viewed lead")

	x.f.HandleMsg(leadViewedMsg{err: errors.New("database is locked")})
	require.Contains(t, logs.String(), "Failed to record a viewed lead")
}

func TestLeadRows(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	ago := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	asking := func(qs ...session.LeadQuestion) session.ChiefLead {
		l := runningLead("a", "Fix the leak")
		l.Questions = qs
		return l
	}
	working := runningLead("a", "Fix the leak")
	working.LastCallStartedAt = ago(5 * time.Second)
	costly := working
	costly.Cost = 1.5

	tests := map[string]struct {
		lead session.ChiefLead
		tool string
		want dialog.LeadRow
	}{
		"a working lead on a tool":  {lead: working, tool: "bash", want: dialog.LeadRow{Status: "working for 5s", Tool: "on bash"}},
		"a working lead on no tool": {lead: working, want: dialog.LeadRow{Status: "working for 5s"}},
		"a lead's cost":             {lead: costly, want: dialog.LeadRow{Status: "working for 5s · $1.50"}},
		"a stopped lead's tool is hidden": {
			lead: session.ChiefLead{SessionID: "a", LastCallState: session.SubagentCallCompleted, FinishedAt: ago(time.Minute)},
			tool: "bash",
			want: dialog.LeadRow{Status: "done for 1m"},
		},
		"a minute shows in minutes": {
			lead: session.ChiefLead{SessionID: "a", LastCallState: session.SubagentCallFailed, FinishedAt: ago(time.Minute)},
			want: dialog.LeadRow{Status: "error for 1m"},
		},
		"a cancelled lead": {
			lead: session.ChiefLead{SessionID: "a", LastCallState: session.SubagentCallCancelled, FinishedAt: ago(time.Minute)},
			want: dialog.LeadRow{Status: "cancelled for 1m"},
		},
		"a lead seen since it ended": {
			lead: session.ChiefLead{SessionID: "a", LastCallState: session.SubagentCallCompleted, FinishedAt: ago(2 * time.Minute), ViewedAt: ago(time.Minute)},
			want: dialog.LeadRow{Status: "idle for 2m"},
		},
		"a lead that never ran": {lead: session.ChiefLead{SessionID: "a"}, want: dialog.LeadRow{Status: "idle"}},
		"a done lead waits on nothing": {
			lead: session.ChiefLead{SessionID: "a", LastCallState: session.SubagentCallCompleted, FinishedAt: ago(time.Minute)},
			want: dialog.LeadRow{Status: "done for 1m"},
		},
		"a lead waiting on its job": {
			lead: session.ChiefLead{SessionID: "a", LastCallState: session.SubagentCallCompleted, FinishedAt: ago(time.Minute), WaitingOn: "job: Watch #409/#410"},
			want: dialog.LeadRow{Status: "waiting for 1m", Tool: "on job: Watch #409/#410"},
		},
		"the chief's proposal": {
			lead: asking(session.LeadQuestion{ID: 1, Body: "Which branch?", State: session.QuestionProposed, Proposal: "main\nsince it's live", CreatedAt: ago(time.Second)}),
			want: dialog.LeadRow{Status: "needs you for 1s", Question: "Which branch?", Note: "chief proposes: main"},
		},
		"a proposal with no text": {
			lead: asking(session.LeadQuestion{ID: 1, Body: "Which branch?", State: session.QuestionProposed, CreatedAt: ago(time.Second)}),
			want: dialog.LeadRow{Status: "needs you for 1s", Question: "Which branch?"},
		},
		"a question whose wake was held": {
			lead: asking(session.LeadQuestion{ID: 1, Body: "Which branch?", State: session.QuestionOpen, WakeHeldAt: 5, WakeHeldReason: session.WakeHeldBudget, CreatedAt: ago(time.Second)}),
			want: dialog.LeadRow{Status: "needs you for 1s", Question: "Which branch?", Note: "held: wake budget"},
		},
		"a held question the chief has since had": {
			lead: asking(session.LeadQuestion{ID: 1, Body: "Which branch?", State: session.QuestionOpen, NotifiedAt: 6, WakeHeldAt: 5, WakeHeldReason: session.WakeHeldDraft, CreatedAt: ago(time.Second)}),
			want: dialog.LeadRow{Status: "needs you for 1s", Question: "Which branch?"},
		},
		"more questions": {
			lead: asking(
				session.LeadQuestion{ID: 1, Body: "Which branch?", State: session.QuestionOpen, NotifiedAt: 5, CreatedAt: ago(time.Second)},
				session.LeadQuestion{ID: 2, Body: "Squash?", State: session.QuestionOpen, NotifiedAt: 5, CreatedAt: ago(time.Second)},
			),
			want: dialog.LeadRow{Status: "needs you for 1s", Question: "Which branch?", Note: "+1 more"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newLeadsFixture(t)
			x.now = now
			x.ws.leads = []session.ChiefLead{tc.lead}
			x.ws.tools = map[string]string{"a": tc.tool}
			x.run(t, x.f.Observe(loadSessionMsg{}))

			rows := x.f.rows()
			require.Len(t, rows, 1)
			got := dialog.LeadRow{Status: rows[0].Status, Question: rows[0].Question, Note: rows[0].Note, Tool: rows[0].Tool}
			require.Equal(t, tc.want, got)
		})
	}
}

func chiefAsk(id int64, body string) session.LeadQuestion {
	return session.LeadQuestion{ID: id, LeadSessionID: "chief", ChiefSessionID: "chief", Body: body, State: session.QuestionOpen}
}

func TestAChiefWindowReloadsItsAsksWhenAQuestionChanges(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.asks = []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?")}
	x.run(t, x.f.Observe(loadSessionMsg{}))
	require.Equal(t, x.ws.asks, x.f.asks)

	x.ws.asks = append(x.ws.asks, chiefAsk(42, "Tag v0.1.1?"))
	relayouts := x.host.relayouts
	x.run(t, x.f.Observe(pubsub.Event[agent.LeadQuestionChanged]{Payload: agent.LeadQuestionChanged{QuestionID: 42, LeadID: "chief", ChiefID: "chief"}}))

	require.Equal(t, []int64{41, 42}, []int64{x.f.asks[0].ID, x.f.asks[1].ID})
	require.Greater(t, x.host.relayouts, relayouts, "the pills make room for the new ask")
}

func TestAChiefWindowRelaysOutOnlyWhenItsAsksChange(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		next     []session.LeadQuestion
		asksErr  error
		want     []session.LeadQuestion
		relayout bool
	}{
		"the same asks": {
			next: []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?")},
			want: []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?")},
		},
		"another ask with the same body": {
			next:     []session.LeadQuestion{chiefAsk(42, "Point ferry at v0.1.1?")},
			want:     []session.LeadQuestion{chiefAsk(42, "Point ferry at v0.1.1?")},
			relayout: true,
		},
		"asks that fail to load": {
			asksErr: errors.New("TLY-88 is down"),
			want:    []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?")},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newLeadsFixture(t)
			x.ws.asks = []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?")}
			x.run(t, x.f.Observe(loadSessionMsg{}))
			relayouts := x.host.relayouts

			x.ws.asks = tc.next
			x.ws.asksErr = tc.asksErr
			x.run(t, x.f.Observe(questionEvent()))

			require.Equal(t, tc.want, x.f.asks)
			require.Equal(t, tc.relayout, x.host.relayouts > relayouts)
		})
	}
}

func TestAWindowWithoutTheChiefLoadsNoAsks(t *testing.T) {
	t.Parallel()
	x := newLeadsFixture(t)
	x.ws.chief = ""
	x.ws.asks = []session.LeadQuestion{chiefAsk(41, "Point ferry at v0.1.1?")}

	x.run(t, x.f.Observe(questionEvent()))

	require.Empty(t, x.f.asks)
}
