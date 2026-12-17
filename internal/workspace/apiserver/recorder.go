package apiserver

import (
	"bytes"
	"cmp"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/app/branchsummaries"
	"github.com/Broderick-Westrope/anvil/internal/journal"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// maxMessageMemos bounds the per-message memos; past it the oldest tenth
// are evicted.
const maxMessageMemos = 4096

// recorder turns what the app's services publish into journal entries. Its
// taps run on the publisher's goroutine, so entries follow publish order.
type recorder struct {
	j *journal.Journal
	// onLeads is told of changes that may change the chief's leads, with
	// the question that changed, or 0.
	onLeads func(questionID int64)
	// onBusy is told of each session starting or stopping work.
	onBusy func(sessionID string, busy bool)

	mu       sync.Mutex
	messages map[string]messageMemo
	// ended are task calls the recorder saw end.
	ended map[string]bool
}

// messageMemo is what the recorder last stamped for a message: enough to
// drop stale snapshots and to tell when an update only grew the last part.
type messageMemo struct {
	revision uint64
	parts    int
	lastType string
	lastText string
	prefix   []byte
	// rest is the last part's encoding with its streaming text left out,
	// so an update that also changed another field of it isn't an append.
	rest    []byte
	deleted bool
}

func newRecorder(j *journal.Journal) *recorder {
	return &recorder{j: j, messages: map[string]messageMemo{}}
}

// attach taps every event source of a. It replaces any earlier tap, and
// the package-global sources (MCP, LSP, skills) have one tap slot each, so
// one recorder per process.
func (r *recorder) attach(a *app.App) {
	if t, ok := a.Sessions.(pubsub.Tapper[session.Session]); ok {
		t.Tap(r.session)
	}
	if t, ok := a.Messages.(pubsub.Tapper[message.Message]); ok {
		t.Tap(r.message)
	}
	if t, ok := a.Permissions.(pubsub.Tapper[permission.PermissionRequest]); ok {
		t.Tap(r.permission)
	}
	if t, ok := a.Permissions.(interface {
		TapNotifications(func(pubsub.Event[permission.PermissionNotification]))
	}); ok {
		t.TapNotifications(r.permissionNotification)
	}
	if b := a.AgentNotifications(); b != nil {
		b.Tap(r.notification)
	}
	mcp.TapEvents(r.mcp)
	app.TapLSPEvents(r.lsp)
	skills.TapEvents(r.skills)
	if a.BranchSummaries != nil {
		a.BranchSummaries.Tap(r.branchSummary)
	}
	a.OnCoordinator(func(c agent.Coordinator) {
		t, ok := c.(interface{ TapAgentEvents(agent.AgentEventTaps) })
		if !ok {
			return
		}
		t.TapAgentEvents(agent.AgentEventTaps{
			SteersReturned: r.steersReturned,
			Calls:          r.subagentCall,
			Questions:      r.leadQuestion,
			Busy:           r.busy,
		})
	})
}

func (r *recorder) record(typ string, class api.Class, scope, key string, data any) uint64 {
	raw, err := json.Marshal(data)
	if err != nil {
		slog.Error("Failed to encode event for the api journal", "type", typ, "error", err)
		return 0
	}
	return r.j.Append(journal.Entry{Type: typ, Class: class, Scope: scope, Key: key, Data: raw})
}

func (r *recorder) leadsChanged(questionID int64) {
	if r.onLeads != nil {
		r.onLeads(questionID)
	}
}

func (r *recorder) session(ev pubsub.Event[session.Session]) {
	r.leadsChanged(0)
	data := apiconv.Session(ev.Payload)
	key := "session:" + ev.Payload.ID
	switch ev.Type {
	case pubsub.CreatedEvent:
		r.record(api.EventSessionCreated, api.ClassOrdered, api.ScopeProject, key, data)
	case pubsub.DeletedEvent:
		r.record(api.EventSessionDeleted, api.ClassOrdered, api.ScopeProject, key, data)
	default:
		r.record(api.EventSessionUpdated, api.ClassState, api.ScopeProject, key, data)
	}
}

func (r *recorder) message(ev pubsub.Event[message.Message]) {
	msg := ev.Payload
	scope := api.SessionScope(msg.SessionID)
	key := "message:" + msg.ID

	r.mu.Lock()
	defer r.mu.Unlock()
	memo, known := r.messages[msg.ID]
	if known && msg.Revision != 0 && msg.Revision <= memo.revision {
		// A flush that took its snapshot earlier published later; the
		// journal already has a newer state of this message, or its
		// delete.
		return
	}
	if ev.Type == pubsub.DeletedEvent {
		r.messages[msg.ID] = messageMemo{revision: msg.Revision, deleted: true}
		r.recordMessage(api.EventMessageDeleted, api.ClassOrdered, scope, key, msg)
		return
	}
	if known && memo.deleted {
		// Deleted messages don't come back; this is a write that lost
		// the race with the delete.
		return
	}
	next := memoOf(msg)
	if !known && len(r.messages) >= maxMessageMemos {
		r.evictOldest()
	}
	if ev.MustDeliver {
		// Terminal: nothing appends to this state, so keep only what
		// orders later snapshots.
		r.messages[msg.ID] = messageMemo{revision: next.revision}
	} else {
		r.messages[msg.ID] = next
	}

	switch {
	case ev.Type == pubsub.CreatedEvent:
		r.recordMessage(api.EventMessageCreated, api.ClassOrdered, scope, key, msg)
	case !ev.MustDeliver && known && grewLastPart(memo, next):
		r.j.Append(journal.Entry{
			Type: api.EventMessageAppend, Class: api.ClassAppend, Scope: scope, Key: key,
			Append: &api.PartAppend{
				MessageID: msg.ID, Part: next.parts - 1,
				Offset: len(memo.lastText), Text: next.lastText[len(memo.lastText):],
			},
		})
	case ev.MustDeliver:
		r.recordMessage(api.EventMessageUpdated, api.ClassOrdered, scope, key, msg)
	default:
		r.recordMessage(api.EventMessageUpdated, api.ClassState, scope, key, msg)
	}
}

func (r *recorder) recordMessage(typ string, class api.Class, scope, key string, msg message.Message) {
	wire, err := apiconv.Message(msg)
	if err != nil {
		slog.Error("Failed to convert message for the api journal", "error", err)
		return
	}
	r.record(typ, class, scope, key, wire)
}

// evictOldest drops the tenth of memos with the lowest revisions. Revisions
// grow with every snapshot, so these are the messages idle the longest.
func (r *recorder) evictOldest() {
	revisions := make([]uint64, 0, len(r.messages))
	for _, m := range r.messages {
		revisions = append(revisions, m.revision)
	}
	slices.Sort(revisions)
	cutoff := revisions[len(revisions)/10]
	for id, m := range r.messages {
		if m.revision <= cutoff {
			delete(r.messages, id)
		}
	}
}

func grewLastPart(prev, next messageMemo) bool {
	return prev.parts == next.parts && prev.parts > 0 &&
		prev.lastType == next.lastType && next.lastType != "" &&
		len(next.lastText) > len(prev.lastText) &&
		strings.HasPrefix(next.lastText, prev.lastText) &&
		bytes.Equal(prev.prefix, next.prefix) &&
		bytes.Equal(prev.rest, next.rest)
}

// memoOf records the message's last part's text, if it is a kind that
// streams, and the encoding of every part before it.
func memoOf(msg message.Message) messageMemo {
	memo := messageMemo{revision: msg.Revision, parts: len(msg.Parts)}
	if memo.parts == 0 {
		return memo
	}
	var rest message.ContentPart
	switch p := msg.Parts[memo.parts-1].(type) {
	case message.TextContent:
		memo.lastType, memo.lastText = "text", p.Text
		p.Text = ""
		rest = p
	case message.ReasoningContent:
		memo.lastType, memo.lastText = "reasoning", p.Thinking
		p.Thinking = ""
		rest = p
	case message.ToolCall:
		memo.lastType, memo.lastText = "tool_call:"+p.ID, p.Input
		p.Input = ""
		rest = p
	default:
		return memo
	}
	prefix, err := message.EncodeParts(msg.Parts[:memo.parts-1])
	if err != nil {
		memo.lastType = ""
		return memo
	}
	restRaw, err := message.EncodeParts([]message.ContentPart{rest})
	if err != nil {
		memo.lastType = ""
		return memo
	}
	memo.prefix = prefix
	memo.rest = restRaw
	return memo
}

func (r *recorder) permission(ev pubsub.Event[permission.PermissionRequest]) {
	data := apiconv.PermissionRequest(ev.Payload)
	if ev.Type == pubsub.CreatedEvent {
		r.record(api.EventPermissionRequested, api.ClassOrdered, api.ScopeGlobal, "permission:"+ev.Payload.ID, data)
		return
	}
	r.record(api.EventPermissionReviewed, api.ClassState, api.ScopeGlobal, "permission:"+ev.Payload.ID, data)
}

func (r *recorder) permissionNotification(ev pubsub.Event[permission.PermissionNotification]) {
	n := ev.Payload
	if !n.Granted && !n.Denied {
		// Request announces a prompt this way before it opens; the
		// permission.requested event already carries that.
		return
	}
	resolved := api.PermissionResolved{
		ToolCallID: n.ToolCallID, RequestID: n.RequestID, Granted: n.Granted, Denied: n.Denied, Reason: n.Reason,
		Outcome: api.PermissionDenied,
	}
	if n.Granted {
		resolved.Outcome = api.PermissionGranted
	}
	if n.RequestID != "" {
		resolved.Client = cmp.Or(n.Client, app.LocalClientID)
	}
	r.record(api.EventPermissionResolved, api.ClassOrdered, api.ScopeGlobal, "", resolved)
}

func (r *recorder) notification(ev pubsub.Event[notify.Notification]) {
	n := ev.Payload
	r.record(api.EventNotification, api.ClassOrdered, api.ScopeGlobal, "", api.Notification{
		SessionID: n.SessionID, SessionTitle: n.SessionTitle, Type: string(n.Type), ProviderID: n.ProviderID,
		Error: n.Error, Detail: n.Detail, WaitMillis: n.Wait.Milliseconds(),
	})
}

func (r *recorder) busy(ev pubsub.Event[agent.SessionBusyChanged]) {
	r.leadsChanged(0)
	if r.onBusy != nil {
		r.onBusy(ev.Payload.SessionID, ev.Payload.Busy)
	}
}

func (r *recorder) subagentCall(ev pubsub.Event[agent.SubagentCallChanged]) {
	c := ev.Payload
	r.leadsChanged(0)
	r.recordCall(api.SubagentCallChanged{CallID: c.CallID, SessionID: c.SessionID, ParentID: c.ParentID, State: string(c.State)})
}

// recordCall records a task call's state, stamped now. Once a call is
// recorded ended it is never recorded running again: the derived
// publisher reads running calls from leases, which may outlive the end by
// a moment. The check and the record share the lock, so they can't
// interleave with an end.
func (r *recorder) recordCall(c api.SubagentCallChanged) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	running := c.State == string(session.SubagentCallRunning)
	if running && r.ended[c.CallID] {
		return false
	}
	if !running {
		if r.ended == nil {
			r.ended = map[string]bool{}
		}
		r.ended[c.CallID] = true
	}
	c.UpdatedAt = time.Now().UnixMilli()
	r.record(api.EventSubagentCallChanged, api.ClassState, api.SessionScope(c.ParentID), "call:"+c.CallID, c)
	return true
}

func (r *recorder) callEnded(callID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended[callID]
}

// forgetEndedCalls drops the ended calls whose leases are gone, leases
// being the calls still holding one.
func (r *recorder) forgetEndedCalls(leases map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range r.ended {
		if !leases[id] {
			delete(r.ended, id)
		}
	}
}

// leadQuestion leaves recording the question to the leads publisher, which
// reads it whole from the database off this goroutine.
func (r *recorder) leadQuestion(ev pubsub.Event[agent.LeadQuestionChanged]) {
	r.leadsChanged(ev.Payload.QuestionID)
}

func (r *recorder) steersReturned(ev pubsub.Event[agent.SubagentSteersReturned]) {
	s := ev.Payload
	r.leadsChanged(0)
	if ev.Type != pubsub.CreatedEvent {
		// A take's nudge: the returned_steers entity shows it.
		return
	}
	r.record(api.EventSteersReturned, api.ClassOrdered, api.SessionScope(s.RootSessionID), "",
		api.SteersReturned{ID: s.ID, RootSessionID: s.RootSessionID, SessionID: s.SessionID, Steers: s.Steers, Reason: s.Reason, Client: s.Client})
}

func (r *recorder) mcp(ev pubsub.Event[mcp.Event]) {
	e := ev.Payload
	r.record(api.EventMCPChanged, api.ClassState, api.ScopeProject, "mcp:"+e.Name, api.MCPChanged{
		Kind: mcpKind(e.Type), Name: e.Name, State: e.State.String(), Error: errString(e.Error),
		Tools: e.Counts.Tools, Prompts: e.Counts.Prompts, Resources: e.Counts.Resources,
	})
}

// lsp leaves recording language servers to the derived publisher, which
// reads their diagnostic counts off this goroutine.
func (r *recorder) lsp(pubsub.Event[app.LSPEvent]) {
	r.leadsChanged(0)
}

func (r *recorder) skills(ev pubsub.Event[skills.Event]) {
	r.record(api.EventSkillsChanged, api.ClassState, api.ScopeProject, "skills", skillStates(ev.Payload.States))
}

func skillStates(in []*skills.SkillState) []api.SkillState {
	states := make([]api.SkillState, 0, len(in))
	for _, s := range in {
		states = append(states, api.SkillState{Name: s.Name, Path: s.Path, State: skillStateName(s.State), Error: errString(s.Err)})
	}
	return states
}

func (r *recorder) branchSummary(ev pubsub.Event[branchsummaries.Event]) {
	e := ev.Payload
	r.record(api.EventBranchSummaryChanged, api.ClassState, api.SessionScope(e.SessionID), "branch_summary:"+e.SessionID,
		api.BranchSummaryChanged{
			SessionID: e.SessionID, RunID: e.RunID, Agent: e.Agent, State: string(e.State),
			SummaryID: e.SummaryID, Error: errString(e.Err),
		})
}
