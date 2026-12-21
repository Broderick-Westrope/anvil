package model

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/chat"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

// leadsRefreshInterval is the least time between two loads of the leads.
const leadsRefreshInterval = 250 * time.Millisecond

// leadsResyncInterval is how often the leads reload while one works or
// has a question, for changes whose events never reach this process or
// were dropped.
const leadsResyncInterval = 30 * time.Second

// leadsKey toggles the Leads panel in a chief window. It is the keymap's
// binding, which the subagent composer lets through.
var leadsKey = DefaultKeyMap().Leads

// leadsWorkspace is what the leads feature asks of the workspace.
type leadsWorkspace interface {
	ChiefSessionID() string
	ChiefLeads(ctx context.Context, chiefSessionID string) ([]workspace.ChiefLead, error)
	ChiefAsks(ctx context.Context, chiefSessionID string) ([]session.LeadQuestion, error)
	MarkLeadViewed(ctx context.Context, sessionID string) error
	AgentIsSessionBusy(sessionID string) bool
	AgentSubagentRunning(childSessionID string) bool
}

// leadsFeature is a chief window's view of its leads: the header chips,
// the Leads panel and the toasts when a lead needs the user or fails. It
// loads the leads on the events that can change them, throttled so a
// stream of events costs at most one load per leadsRefreshInterval. It
// polls only while a lead works or has a question, or the last load
// failed, every leadsResyncInterval, since another process ending a
// lead's call publishes no event here and a dropped busy event would leave
// chiefBusy stale. Outside a chief window it does nothing, except give a
// steer row's drill-in the state of the subagent it steered, lead or not
// (showSteerTarget), so that lookup lives in one place.
type leadsFeature struct {
	host featureHost
	com  *common.Common
	ws   leadsWorkspace
	now  func() time.Time
	// after delivers msg after d; tea.Tick outside tests.
	after func(d time.Duration, msg tea.Msg) tea.Cmd

	// leads are the last loaded leads, and chiefBusy whether the chief's
	// own turn ran then.
	leads     []workspace.ChiefLead
	chiefBusy bool
	asks      []session.LeadQuestion
	// views are leads as shown, in panel order.
	views []leadView
	// primed is set by the first load, so only later changes toast; prev
	// is each lead's state at the last load.
	primed bool
	prev   map[string]leadState
	// viewing is the lead session on screen, or "".
	viewing string
	// blurred is set while the terminal reports the window unfocused, so
	// a lead on screen isn't being looked at.
	blurred bool

	// scheduled is set while a load waits on its timer, loading while one
	// runs, and dirty when a trigger came during either.
	scheduled, loading, dirty bool
	// lastLoad is when the last load started.
	lastLoad time.Time
	ticking  bool
	// resyncing is set while a resync waits on its timer, and loadFailed
	// while the last load failed, so the resync retries it and only the
	// first failure warns.
	resyncing  bool
	loadFailed bool
}

func newLeadsFeature(host featureHost, com *common.Common, ws leadsWorkspace) *leadsFeature {
	return &leadsFeature{host: host, com: com, ws: ws, now: time.Now, after: tickAfter, prev: map[string]leadState{}}
}

func tickAfter(d time.Duration, msg tea.Msg) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return msg })
}

type (
	// leadsRefreshMsg starts a scheduled load.
	leadsRefreshMsg struct{}
	// leadsLoadedMsg carries the chief's leads and asks, or the error loading
	// them.
	leadsLoadedMsg struct {
		chief     string
		leads     []workspace.ChiefLead
		asks      []session.LeadQuestion
		keepAsks  bool
		chiefBusy bool
		err       error
	}
	// leadViewedMsg reports a viewed_at write.
	leadViewedMsg struct{ err error }
	// leadsTickMsg re-renders the panel's ages.
	leadsTickMsg struct{}
	// leadsResyncMsg reloads the leads while one works or has a question.
	leadsResyncMsg struct{}
	// leadsChangedMsg says the loaded leads changed, for the features that
	// read them.
	leadsChangedMsg struct{}
	// actionOpenLeads is the palette's Leads entry.
	actionOpenLeads struct{}
)

func (f *leadsFeature) chief() string { return f.ws.ChiefSessionID() }

// Observe implements feature: it refreshes on what can change the leads,
// and gives a steer's drill-in its lead's state. A lead on screen is
// recorded viewed only while the window has focus, and on regaining it.
func (f *leadsFeature) Observe(msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case util.ToolDrillInMsg:
		f.showSteerTarget(m)
		return nil
	case tea.BlurMsg:
		f.blurred = true
		return nil
	case tea.FocusMsg:
		f.blurred = false
		return f.markViewedIfUnseen()
	}
	switch msg.(type) {
	case loadSessionMsg, pubsub.Event[agent.SubagentCallChanged], pubsub.Event[agent.LeadQuestionChanged],
		pubsub.Event[agent.SessionBusyChanged], pubsub.Event[session.Session], pubsub.Event[message.Message]:
	default:
		return nil
	}
	chief := f.chief()
	if chief == "" {
		return nil
	}
	switch msg := msg.(type) {
	case loadSessionMsg:
		f.leads, f.views, f.asks, f.primed = nil, nil, nil, false
		clear(f.prev)
		return f.refreshNow()
	case pubsub.Event[agent.SubagentCallChanged]:
		if msg.Payload.ParentID != chief {
			return nil
		}
		var viewed tea.Cmd
		if msg.Payload.SessionID == f.viewing && !f.blurred && msg.Payload.State != session.SubagentCallRunning {
			viewed = f.markViewed(f.viewing)
		}
		return tea.Batch(viewed, f.trigger())
	case pubsub.Event[agent.LeadQuestionChanged]:
		if msg.Payload.ChiefID == chief {
			return f.trigger()
		}
	case pubsub.Event[agent.SessionBusyChanged]:
		if msg.Payload.SessionID == chief {
			return f.trigger()
		}
	case pubsub.Event[session.Session]:
		if msg.Payload.ParentSessionID == chief {
			return f.trigger()
		}
	case pubsub.Event[message.Message]:
		created := msg.Type == pubsub.CreatedEvent
		finished := msg.Type == pubsub.UpdatedEvent && msg.Payload.IsFinished()
		if (created || finished) && f.isLead(msg.Payload.SessionID) {
			return f.trigger()
		}
	}
	return nil
}

// lead is the lead row of sessionID as last loaded.
func (f *leadsFeature) lead(sessionID string) (workspace.ChiefLead, bool) {
	view, ok := f.view(sessionID)
	return view.lead, ok
}

// view is how the lead of sessionID shows, as last loaded.
func (f *leadsFeature) view(sessionID string) (leadView, bool) {
	i := slices.IndexFunc(f.views, func(v leadView) bool { return v.lead.SessionID == sessionID })
	if i < 0 {
		return leadView{}, false
	}
	return f.views[i], true
}

// showSteerTarget records, on a steer about to open its drill-in, the
// state of the subagent it steered: a lead's as the Leads panel shows it,
// else whether it runs, or nothing when the steer doesn't name it. It
// runs in any window, since a lead's own steers steer other subagents.
func (f *leadsFeature) showSteerTarget(drill util.ToolDrillInMsg) {
	item, ok := drill.ToolItem.(*chat.AgentToolMessageItem)
	if !ok {
		return
	}
	target := item.SteerTarget()
	view, isLead := f.view(target)
	switch {
	case target == "":
		item.SetTargetState("")
	case isLead:
		item.SetTargetState(view.state.String())
	case f.ws.AgentSubagentRunning(target):
		item.SetTargetState("working")
	default:
		item.SetTargetState("stopped")
	}
}

func (f *leadsFeature) isLead(sessionID string) bool {
	return sessionID != "" && slices.ContainsFunc(f.leads, func(l workspace.ChiefLead) bool { return l.SessionID == sessionID })
}

// trigger asks for a load: the first trigger schedules one a refresh
// interval out, and later ones, until it runs, only mark it dirty.
func (f *leadsFeature) trigger() tea.Cmd {
	if f.scheduled || f.loading {
		f.dirty = true
		return nil
	}
	f.scheduled = true
	return f.after(leadsRefreshInterval, leadsRefreshMsg{})
}

// refreshNow loads at once, unless a load is already on its way.
func (f *leadsFeature) refreshNow() tea.Cmd {
	if f.scheduled || f.loading {
		f.dirty = true
		return nil
	}
	return f.load()
}

func (f *leadsFeature) load() tea.Cmd {
	chief := f.chief()
	if chief == "" {
		return nil
	}
	f.scheduled, f.loading, f.dirty = false, true, false
	f.lastLoad = f.now()
	return func() tea.Msg {
		ctx := context.Background()
		leads, err := f.ws.ChiefLeads(ctx, chief)
		if err != nil {
			return leadsLoadedMsg{chief: chief, err: err}
		}
		msg := leadsLoadedMsg{chief: chief, leads: leads, chiefBusy: f.ws.AgentIsSessionBusy(chief)}
		msg.asks, err = f.ws.ChiefAsks(ctx, chief)
		if err != nil {
			slog.Warn("Failed to load the chief's asks; keeping the last ones", "error", err)
			msg.keepAsks = true
		}
		return msg
	}
}

// HandleMsg implements feature, claiming the feature's own messages.
func (f *leadsFeature) HandleMsg(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case leadsRefreshMsg:
		return f.load(), true
	case leadsLoadedMsg:
		return f.loaded(msg), true
	case leadsChangedMsg:
		return nil, true
	case leadViewedMsg:
		if msg.err != nil {
			slog.Warn("Failed to record a viewed lead", "error", msg.err)
		}
		return f.trigger(), true
	case leadsTickMsg:
		f.refreshPanel()
		f.ticking = f.wantsTick()
		if f.ticking {
			return f.after(time.Second, leadsTickMsg{}), true
		}
		return nil, true
	case leadsResyncMsg:
		f.resyncing = false
		if f.wantsResync() {
			return f.refreshNow(), true
		}
		return nil, true
	}
	return nil, false
}

// loaded applies a load and schedules the next when a trigger came while
// it ran, no sooner than a refresh interval after it started.
func (f *leadsFeature) loaded(msg leadsLoadedMsg) tea.Cmd {
	f.loading = false
	var next tea.Cmd
	if f.dirty {
		f.dirty, f.scheduled = false, true
		next = f.after(max(0, leadsRefreshInterval-f.now().Sub(f.lastLoad)), leadsRefreshMsg{})
	}
	if msg.err != nil {
		slog.Warn("Failed to load the chief's leads", "error", msg.err)
		var warn tea.Cmd
		if !f.loadFailed {
			warn = util.ReportWarn(fmt.Sprintf("Couldn't load the leads; retrying every %s", leadsResyncInterval))
		}
		f.loadFailed = true
		return tea.Batch(next, warn, f.startResync())
	}
	f.loadFailed = false
	if msg.chief != f.chief() {
		return next
	}
	f.leads, f.chiefBusy = msg.leads, msg.chiefBusy
	toast := f.rederive()
	f.refreshPanel()
	if !msg.keepAsks && !slices.EqualFunc(f.asks, msg.asks, func(a, b session.LeadQuestion) bool { return a.ID == b.ID }) {
		f.asks = msg.asks
		f.host.Relayout()
	}
	changed := func() tea.Msg { return leadsChangedMsg{} }
	return tea.Batch(next, toast, changed, f.startTick(), f.startResync())
}

// rederive rebuilds the views and returns the toast for leads that newly
// need the user or failed since the last load.
func (f *leadsFeature) rederive() tea.Cmd {
	f.views = f.views[:0]
	for _, lead := range f.leads {
		f.views = append(f.views, viewLead(lead, f.chiefBusy, lead.SessionID == f.viewing))
	}
	slices.SortStableFunc(f.views, func(a, b leadView) int {
		return cmp.Or(cmp.Compare(a.state, b.state), cmp.Compare(b.lead.StateSince, a.lead.StateSince))
	})
	var alerts []leadView
	seen := make(map[string]leadState, len(f.views))
	for _, v := range f.views {
		seen[v.lead.SessionID] = v.state
		prev, had := f.prev[v.lead.SessionID]
		if f.primed && (v.state == leadNeedsYou || v.state == leadError) && (!had || prev != v.state) {
			alerts = append(alerts, v)
		}
	}
	f.prev, f.primed = seen, true
	return leadsToast(alerts)
}

// leadsToast is one toast for alerts, coalesced when there are several.
func leadsToast(alerts []leadView) tea.Cmd {
	switch len(alerts) {
	case 0:
		return nil
	case 1:
		v := alerts[0]
		if v.state == leadError {
			return util.ReportWarn("Stopped with an error: " + leadTitle(v.lead))
		}
		text := "Needs you: " + leadTitle(v.lead)
		if q := firstLine(v.asking[0].Body); q != "" {
			text += " — " + q
		}
		if held := heldNote(v.asking[0]); held != "" {
			text += " (" + held + ")"
		}
		return util.ReportInfo(text)
	}
	needs := 0
	for _, v := range alerts {
		if v.state == leadNeedsYou {
			needs++
		}
	}
	switch needs {
	case len(alerts):
		return util.ReportInfo(fmt.Sprintf("%d leads need you", needs))
	case 0:
		return util.ReportWarn(fmt.Sprintf("%d leads stopped with an error", len(alerts)))
	}
	return util.ReportWarn(fmt.Sprintf("%d leads need you or stopped with an error", len(alerts)))
}

func leadTitle(l workspace.ChiefLead) string {
	return cmp.Or(firstLine(l.Title), l.Handle)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// wantsTick reports whether ages are on show or moving: the panel is open
// or a lead works.
func (f *leadsFeature) wantsTick() bool {
	if f.host.Dialogs().ContainsDialog(dialog.LeadsID) {
		return true
	}
	return f.working()
}

// working reports whether a lead shows working.
func (f *leadsFeature) working() bool {
	return slices.ContainsFunc(f.views, func(v leadView) bool { return v.state == leadWorking })
}

// wantsResync reports whether a change may come with no event here: a
// lead works, which another process may end, waits on a job, whose end
// isn't a lead event, or has a question, whose state hangs on the chief's
// busy events. A failed load is retried too.
func (f *leadsFeature) wantsResync() bool {
	return f.loadFailed || f.working() || slices.ContainsFunc(f.views, func(v leadView) bool { return v.state == leadWaiting }) ||
		slices.ContainsFunc(f.leads, func(l workspace.ChiefLead) bool { return len(l.Questions) > 0 })
}

func (f *leadsFeature) startResync() tea.Cmd {
	if f.resyncing || !f.wantsResync() {
		return nil
	}
	f.resyncing = true
	return f.after(leadsResyncInterval, leadsResyncMsg{})
}

func (f *leadsFeature) startTick() tea.Cmd {
	if f.ticking || !f.wantsTick() {
		return nil
	}
	f.ticking = true
	return f.after(time.Second, leadsTickMsg{})
}

// markViewed records, in a command, that the user viewed the lead id.
func (f *leadsFeature) markViewed(id string) tea.Cmd {
	return func() tea.Msg {
		return leadViewedMsg{err: f.ws.MarkLeadViewed(context.Background(), id)}
	}
}

// markViewedIfUnseen records the lead on screen as viewed when it has
// activity the user hasn't seen, as when the window regains focus.
func (f *leadsFeature) markViewedIfUnseen() tea.Cmd {
	for _, l := range f.leads {
		if l.SessionID == f.viewing && l.Unseen() {
			return f.markViewed(l.SessionID)
		}
	}
	return nil
}

// DrillInChanged implements drillInFeature: opening and leaving a lead
// both record it as viewed. A lead's subagents drilled into on top of it
// still view it.
func (f *leadsFeature) DrillInChanged(*Chat) tea.Cmd {
	id := f.host.DrilledChildSessionID()
	if id == f.viewing || f.chief() == "" {
		return nil
	}
	old := f.viewing
	f.viewing = id
	var cmds []tea.Cmd
	for _, lead := range []string{old, id} {
		if f.isLead(lead) {
			cmds = append(cmds, f.markViewed(lead))
		}
	}
	if f.primed {
		// Viewing a lead can only clear a state that toasts.
		f.rederive()
		f.refreshPanel()
	}
	return tea.Batch(cmds...)
}

// HandleKey implements feature: ctrl+x opens the panel in a chief window.
// While it's open the panel has the keys, and closes on ctrl+x itself.
func (f *leadsFeature) HandleKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	if !key.Matches(msg, leadsKey) || f.chief() == "" || f.host.SessionID() == "" {
		return nil, false
	}
	return f.toggle(), true
}

// toggle opens the panel, or closes it when it's open.
func (f *leadsFeature) toggle() tea.Cmd {
	dialogs := f.host.Dialogs()
	if dialogs.ContainsDialog(dialog.LeadsID) {
		dialogs.CloseDialog(dialog.LeadsID)
		return nil
	}
	dialogs.OpenDialog(dialog.NewLeads(f.com, f.rows(), f.host.MainArea))
	return tea.Batch(f.refreshNow(), f.startTick())
}

// refreshPanel updates the open panel's rows in place.
func (f *leadsFeature) refreshPanel() {
	if panel, ok := f.host.Dialogs().Dialog(dialog.LeadsID).(*dialog.Leads); ok {
		panel.SetRows(f.rows())
	}
}

// HandleAction implements feature: the palette entry, and opening a lead
// from the panel.
func (f *leadsFeature) HandleAction(action dialog.Action) (tea.Cmd, bool) {
	switch action := action.(type) {
	case actionOpenLeads:
		f.host.Dialogs().CloseDialog(dialog.CommandsID)
		return f.toggle(), true
	case dialog.ActionOpenLead:
		f.host.Dialogs().CloseDialog(dialog.LeadsID)
		if action.SessionID == f.host.ViewedChildSessionID() {
			return nil, true
		}
		f.host.ClearDrillIns()
		return func() tea.Msg {
			return util.AgentDrillInMsg{SessionID: action.SessionID, Label: action.Title}
		}, true
	}
	return nil, false
}

// PaletteEntries implements paletteFeature.
func (f *leadsFeature) PaletteEntries() []*dialog.CommandItem {
	if f.chief() == "" || f.host.SessionID() == "" {
		return nil
	}
	return []*dialog.CommandItem{dialog.NewCommandItem(f.com.Styles, "leads", "Leads", "ctrl+x", actionOpenLeads{})}
}

// HelpBindings implements helpFeature: ctrl+x in a chief window with its
// session open.
func (f *leadsFeature) HelpBindings() []key.Binding {
	if f.chief() == "" || f.host.SessionID() == "" {
		return nil
	}
	return []key.Binding{leadsKey}
}

// counts is the number of leads in each state.
func (f *leadsFeature) counts() [leadStateCount]int {
	var n [leadStateCount]int
	for _, v := range f.views {
		n[v.state]++
	}
	return n
}

// chipOrder is the header chips' order, which is also the order they're
// kept in as the header narrows: the last goes first.
var chipOrder = []leadState{leadNeedsYou, leadError, leadDone, leadWorking, leadWaiting, leadInterrupted}

// HeaderChips implements headerChipsFeature: a chip per state with leads,
// idle aside, in chipOrder, with ? and × pinned. Outside a chief window
// there are none.
func (f *leadsFeature) HeaderChips() []headerChip {
	if f.chief() == "" {
		return nil
	}
	n := f.counts()
	var chips []headerChip
	for _, s := range chipOrder {
		if n[s] > 0 {
			chips = append(chips, headerChip{
				text:   s.style(f.com.Styles).Render(fmt.Sprintf("%s %d", s.glyph(), n[s])),
				pinned: s == leadNeedsYou || s == leadError,
			})
		}
	}
	return chips
}

// rows is the panel's rows, from views.
func (f *leadsFeature) rows() []dialog.LeadRow {
	now := f.now()
	rows := make([]dialog.LeadRow, 0, len(f.views))
	for _, v := range f.views {
		rows = append(rows, f.row(v, now))
	}
	return rows
}

func (f *leadsFeature) row(v leadView, now time.Time) dialog.LeadRow {
	l := v.lead
	since := l.StateSince
	word := v.state.String()
	if v.state == leadIdle && l.LastCallState == session.SubagentCallCancelled {
		word = "cancelled"
	}
	if v.state == leadNeedsYou {
		since = v.asking[0].CreatedAt
	}
	status := word
	if since > 0 {
		status += " for " + leadAge(now.Sub(time.UnixMilli(since)))
	}
	if l.Cost > 0 {
		status += fmt.Sprintf(" · $%.2f", l.Cost)
	}
	row := dialog.LeadRow{
		SessionID: l.SessionID,
		Group:     v.state.String(),
		Glyph:     v.state.style(f.com.Styles).Render(v.state.glyph()),
		Plain:     v.state.glyph(),
		Title:     leadTitle(l),
		Handle:    l.Handle,
		Status:    status,
		Viewed:    l.SessionID == f.viewing,
	}
	if len(v.asking) > 0 {
		q := v.asking[0]
		row.Question = q.Body
		var notes []string
		if held := heldNote(q); held != "" {
			notes = append(notes, held)
		}
		if q.State == session.QuestionProposed && q.Proposal != "" {
			notes = append(notes, "chief proposes: "+firstLine(q.Proposal))
		}
		if more := len(v.asking) - 1; more > 0 {
			notes = append(notes, fmt.Sprintf("+%d more", more))
		}
		row.Note = strings.Join(notes, " · ")
	}
	if len(v.withChief) > 0 {
		row.WithChief = firstLine(v.withChief[0].Body)
	}
	if v.state == leadWorking && l.CurrentTool != "" {
		row.Tool = "on " + l.CurrentTool
	}
	if l.WaitingOn != "" {
		row.Tool = "on " + l.WaitingOn
	}
	return row
}

// heldNote says why q waits on the user when a held wake kept it from the
// chief, such as "held: wake budget", or "" when the chief has had it.
func heldNote(q session.LeadQuestion) string {
	if q.NotifiedAt != 0 || q.WakeHeldReason == session.WakeHeldNone {
		return ""
	}
	return "held: " + heldWording(q.WakeHeldReason)
}

// heldWording words why a wake was held for the user.
func heldWording(reason session.WakeHeldReason) string {
	switch reason {
	case session.WakeHeldBudget:
		return "wake budget"
	case session.WakeHeldPaused:
		return "paused queue"
	}
	return string(reason)
}

func leadAge(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	}
	return formatQuietAge(d)
}

// chiefBreadcrumb is the breadcrumb's root and separator: "Chief ›" in a
// chief window, whose drill-ins are its leads, and "Main >" elsewhere.
func chiefBreadcrumb(chiefWindow bool) (root, sep string) {
	if chiefWindow {
		return "Chief", " › "
	}
	return "Main", " > "
}
