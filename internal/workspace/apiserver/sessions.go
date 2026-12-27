package apiserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type (
	idRef struct {
		ID string `json:"id"`
	}
	sessionRenameParams struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Custom bool   `json:"custom"`
	}
	sessionPinParams struct {
		ID     string `json:"id"`
		Pinned bool   `json:"pinned"`
		Note   string `json:"note"`
	}
	listUserParams struct {
		SessionID  string `json:"session_id"`
		WorkingDir string `json:"working_dir"`
	}
	leafParams struct {
		SessionID string `json:"session_id"`
		LeafID    string `json:"leaf_id"`
	}
	branchPathParams struct {
		SessionID string `json:"session_id"`
		LeafID    string `json:"leaf_id"`
		CallID    string `json:"call_id"`
		Before    string `json:"before"`
		Limit     int    `json:"limit"`
	}
	leafResult struct {
		LeafID string `json:"leaf_id"`
	}
)

func (s *Server) sessionMethods() map[string]method {
	return map[string]method{
		"session.rename":           {fn: handle(s.sessionRename), mutates: true},
		"session.pin":              {fn: handle(s.sessionPin), mutates: true},
		"session.delete":           {fn: handle(s.sessionDelete), mutates: true},
		"session.move_leaf":        {fn: handle(s.sessionMoveLeaf), mutates: true},
		"session.regenerate_title": {fn: handle(s.sessionRegenerateTitle), mutates: true},
		"session.compact":          {fn: handle(s.sessionCompact), mutates: true},
		"session.carry_results":    {fn: handle(s.sessionCarryResults), mutates: true},
		"message.list_user":        {fn: handle(s.messageListUser), agentAllowed: true},
		"message.branch_path":      {fn: handle(s.messageBranchPath), agentAllowed: true},
		"message.get":              {fn: handle(s.messageGet), agentAllowed: true},
		"message.tree":             {fn: handle(s.messageTree), agentAllowed: true},
		"message.write_metadata":   {fn: handle(s.messageWriteMetadata), mutates: true},
	}
}

func (s *Server) sessionRename(ctx context.Context, _ *callContext, p sessionRenameParams) (api.Session, error) {
	if err := s.ws.RenameSession(ctx, p.ID, p.Title, p.Custom); err != nil {
		return api.Session{}, err
	}
	sess, err := s.ws.GetSession(ctx, p.ID)
	if err != nil {
		return api.Session{}, err
	}
	return apiconv.Session(sess), nil
}

func (s *Server) sessionPin(ctx context.Context, _ *callContext, p sessionPinParams) (empty, error) {
	return empty{}, s.ws.SetSessionPin(ctx, p.ID, p.Pinned, p.Note)
}

func (s *Server) sessionDelete(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.DeleteSession(ctx, p.ID)
}

func (s *Server) messageListUser(ctx context.Context, _ *callContext, p listUserParams) ([]api.Message, error) {
	var msgs []message.Message
	var err error
	if p.SessionID != "" {
		msgs, err = s.ws.ListUserMessages(ctx, p.SessionID)
	} else {
		msgs, err = s.ws.ListUserMessagesByWorkingDir(ctx, p.WorkingDir)
	}
	if err != nil {
		return nil, err
	}
	return apiconv.Messages(msgs)
}

func (s *Server) messageBranchPath(ctx context.Context, _ *callContext, p branchPathParams) (api.Messages, error) {
	if err := s.app.Messages.FlushAll(ctx); err != nil {
		return api.Messages{}, err
	}
	head := s.j.Head()
	if p.Limit > 0 {
		window, err := s.branchWindow(ctx, p)
		window.Seq = s.j.Cursor(head)
		return window, err
	}
	if p.CallID != "" {
		return api.Messages{}, &api.Error{Reason: api.ReasonBadRequest, Message: "call_id needs a limit"}
	}
	msgs, err := s.ws.GetBranchPath(ctx, p.LeafID)
	if err != nil {
		return api.Messages{}, err
	}
	wire, err := apiconv.Messages(msgs)
	if err != nil {
		return api.Messages{}, err
	}
	return api.Messages{Messages: wire, Seq: s.j.Cursor(head)}, nil
}

const maxBranchWindow = 500

func (s *Server) branchWindow(ctx context.Context, p branchPathParams) (api.Messages, error) {
	leaf := p.LeafID
	if leaf == "" {
		sess, err := s.ws.GetSession(ctx, p.SessionID)
		if err != nil {
			return api.Messages{}, err
		}
		leaf = sess.LeafMessageID
	}
	calls, err := s.app.Sessions.ListSubagentCalls(ctx, p.SessionID)
	if err != nil {
		return api.Messages{}, err
	}
	branch, err := s.app.Messages.GetBranchPathIDs(ctx, leaf)
	if err != nil {
		return api.Messages{}, err
	}
	upTo := len(branch)
	if p.Before != "" {
		upTo = slices.Index(branch, p.Before)
		if upTo < 0 {
			return api.Messages{}, &api.Error{Reason: api.ReasonBadRequest, Message: "message " + p.Before + " isn't on the branch"}
		}
	}
	injected := sync.OnceValues(func() ([]message.Message, error) {
		return s.app.Messages.ListByType(ctx, p.SessionID, message.MessageTypeSubagentInjection)
	})
	var runs runIndex
	if len(calls) > 0 {
		runs, err = s.messageRuns(ctx, branch, calls, injected)
		if err != nil {
			return api.Messages{}, err
		}
	}
	runOf := runs.runOf
	limit := min(p.Limit, maxBranchWindow)
	var positions []int
	for i := range upTo {
		if p.CallID == "" || runOf[branch[i]] == p.CallID {
			positions = append(positions, i)
		}
	}
	positions = positions[max(0, len(positions)-limit-1):]
	var msgs []message.Message
	if len(positions) > 0 {
		first := positions[0]
		last := positions[len(positions)-1]
		msgs, err = s.app.Messages.GetBranchPathTail(ctx, branch[last], int64(last-first+1))
		if err != nil {
			return api.Messages{}, err
		}
		msgs = slices.DeleteFunc(msgs, func(msg message.Message) bool {
			return p.CallID != "" && runOf[msg.ID] != p.CallID
		})
	}
	hasEarlier := len(msgs) > limit
	if hasEarlier {
		msgs = windowStart(msgs[0], msgs[1:])
	}
	asks, err := s.settleAsks(ctx, p.SessionID, askCalls(msgs), injected)
	if err != nil {
		return api.Messages{}, err
	}
	tasks, err := s.taskCalls(ctx, msgs)
	if err != nil {
		return api.Messages{}, err
	}
	wire := []api.Message{}
	for _, msg := range msgs {
		msg, trimmed := trimBulkyParts(msg)
		m, err := apiconv.Message(msg)
		if err != nil {
			return api.Messages{}, err
		}
		m.Trimmed = trimmed
		m.CallID = runOf[m.ID]
		wire = append(wire, m)
	}
	leadRuns := []api.LeadRun{}
	for _, call := range calls {
		run := runs.openers[call.ID]
		run.CallID = call.ID
		run.Kind = string(call.Kind)
		run.State = string(call.State)
		run.CreatedAt = call.CreatedAt
		run.FinishedAt = call.FinishedAt
		run.Cost = call.Cost
		leadRuns = append(leadRuns, run)
	}
	return api.Messages{Messages: wire, HasEarlier: hasEarlier, Runs: leadRuns, Asks: asks, Tasks: tasks}, nil
}

func (s *Server) taskCalls(ctx context.Context, msgs []message.Message) ([]api.LeadTask, error) {
	var tasks []api.LeadTask
	var ids []string
	for _, msg := range msgs {
		for _, call := range msg.ToolCalls() {
			id := s.app.Sessions.CreateAgentToolSessionID(msg.ID, call.ID)
			tasks = append(tasks, api.LeadTask{ToolCallID: call.ID, CallID: id})
			ids = append(ids, id)
		}
	}
	stored, err := s.app.Sessions.ListSubagentCallsByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := map[string]session.SubagentCall{}
	for _, call := range stored {
		byID[call.ID] = call
	}
	var ran []api.LeadTask
	for _, task := range tasks {
		if call, ok := byID[task.CallID]; ok {
			task.SessionID = call.SessionID
			task.State = string(call.State)
			ran = append(ran, task)
		}
	}
	return ran, nil
}

type askCall struct {
	toolCallID string
	question   string
	questionID int64
}

func askCalls(msgs []message.Message) []askCall {
	var calls []askCall
	named := map[string]int64{}
	for _, msg := range msgs {
		for _, call := range msg.ToolCalls() {
			if call.Name != agent.AskChiefToolName {
				continue
			}
			var input struct {
				Question string `json:"question"`
			}
			_ = json.Unmarshal([]byte(call.Input), &input)
			calls = append(calls, askCall{toolCallID: call.ID, question: input.Question})
		}
		for _, result := range msg.ToolResults() {
			var metadata agent.AskChiefResponseMetadata
			if result.Name == agent.AskChiefToolName && json.Unmarshal([]byte(result.Metadata), &metadata) == nil {
				named[result.ToolCallID] = metadata.QuestionID
			}
		}
	}
	for i := range calls {
		calls[i].questionID = named[calls[i].toolCallID]
	}
	return calls
}

func (s *Server) settleAsks(ctx context.Context, sessionID string, calls []askCall, injected func() ([]message.Message, error)) ([]api.LeadAsk, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	questions, err := s.app.Sessions.ListLeadQuestions(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	delivered, err := injected()
	if err != nil {
		return nil, err
	}
	byUser := map[int64]bool{}
	for _, msg := range delivered {
		for _, inj := range msg.Injections() {
			if inj.QuestionID != 0 {
				byUser[inj.QuestionID] = answeredByUser(inj)
			}
		}
	}
	matched := map[int64]bool{}
	for _, call := range calls {
		matched[call.questionID] = true
	}
	var asks []api.LeadAsk
	for _, call := range calls {
		i := slices.IndexFunc(questions, func(q session.LeadQuestion) bool {
			if call.questionID != 0 {
				return q.ID == call.questionID
			}
			return !matched[q.ID] && q.Body == call.question
		})
		if i < 0 {
			continue
		}
		q := questions[i]
		matched[q.ID] = true
		asks = append(asks, api.LeadAsk{
			ToolCallID: call.toolCallID, QuestionID: q.ID, State: string(q.State), Answer: q.Answer, ByUser: byUser[q.ID],
		})
	}
	return asks, nil
}

// runIndex attributes a branch's messages to the runs of its session: the
// first run owns the branch up to the first resume of a known call, and each
// resume owns from its injection to the next.
type runIndex struct {
	runOf    map[string]string
	openers  map[string]api.LeadRun
	opening  map[string]message.InjectionContent
	openerAt map[string]int
}

func newRunIndex(branch []string, calls []session.SubagentCall, injected []message.Message) runIndex {
	known := map[string]struct{}{}
	for _, call := range calls {
		known[call.ID] = struct{}{}
	}
	resumes := map[string]message.InjectionContent{}
	openedAt := map[string]int64{}
	for _, msg := range injected {
		i := slices.IndexFunc(msg.Injections(), func(inj message.InjectionContent) bool {
			return inj.Kind == message.InjectionKindResume
		})
		if i < 0 {
			continue
		}
		if _, ok := known[msg.Injections()[i].CallID]; ok {
			resumes[msg.ID] = msg.Injections()[i]
			openedAt[msg.ID] = msg.CreatedAt
		}
	}
	r := runIndex{
		runOf: map[string]string{}, openers: map[string]api.LeadRun{},
		opening: map[string]message.InjectionContent{}, openerAt: map[string]int{},
	}
	current := calls[0].ID
	for i, id := range branch {
		if inj, ok := resumes[id]; ok {
			current = inj.CallID
			if _, seen := r.openers[current]; !seen {
				r.openers[current] = api.LeadRun{
					OpenerID: id, OpenerText: firstRunes(inj.Text, maxOpenerText), Source: string(inj.Source),
					ByUser: answeredByUser(inj), OpenedAt: openedAt[id],
				}
				r.opening[current] = inj
				r.openerAt[current] = i
			}
		}
		r.runOf[id] = current
	}
	return r
}

func (s *Server) messageRuns(ctx context.Context, branch []string, calls []session.SubagentCall, injected func() ([]message.Message, error)) (runIndex, error) {
	resumed, err := injected()
	if err != nil {
		return runIndex{}, err
	}
	r := newRunIndex(branch, calls, resumed)
	if len(branch) > 0 {
		first, err := s.app.Messages.Get(ctx, branch[0])
		if err != nil {
			return runIndex{}, err
		}
		if first.Role == message.User {
			r.openers[calls[0].ID] = api.LeadRun{
				OpenerID: first.ID, OpenerText: firstRunes(first.Content().Text, maxOpenerText), OpenedAt: first.CreatedAt,
			}
		}
	}
	for i, call := range calls {
		run := r.openers[call.ID]
		run.OpenedBy = openedBy(i == 0, call.ID, r.opening[call.ID])
		if at, ok := r.openerAt[call.ID]; ok && run.OpenedBy == "job" {
			for _, id := range branch[at+1:] {
				if r.runOf[id] != call.ID {
					break
				}
				msg, err := s.app.Messages.Get(ctx, id)
				if err != nil {
					return runIndex{}, err
				}
				if msg.MessageType == message.MessageTypeJobEvent {
					run.OpenerText = firstRunes(msg.Content().Text, maxOpenerText)
					break
				}
			}
		}
		r.openers[call.ID] = run
	}
	return r, nil
}

func openedBy(first bool, callID string, inj message.InjectionContent) string {
	switch {
	case first:
		return "brief"
	case strings.HasPrefix(callID, session.UserCloseMessagePrefix):
		return "you"
	case strings.HasPrefix(callID, agent.JobWakeMessagePrefix):
		return "job"
	case answeredByUser(inj):
		return "you"
	}
	return "chief"
}

const userAnswerWords = "The user answered your question q"

func answeredByUser(inj message.InjectionContent) bool {
	return inj.ByUser || inj.QuestionID != 0 && strings.HasPrefix(inj.Text, userAnswerWords)
}

const maxOpenerText = 300

func firstRunes(text string, n int) string {
	for i := range text {
		if n == 0 {
			return text[:i]
		}
		n--
	}
	return text
}

func (s *Server) messageGet(ctx context.Context, _ *callContext, p idRef) (api.Message, error) {
	if err := s.app.Messages.Flush(ctx, p.ID); err != nil {
		return api.Message{}, err
	}
	msg, err := s.app.Messages.Get(ctx, p.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return api.Message{}, &api.Error{Reason: api.ReasonNotFound, Message: "no message " + p.ID}
	}
	if err != nil {
		return api.Message{}, err
	}
	return apiconv.Message(msg)
}

func (s *Server) messageTree(ctx context.Context, _ *callContext, p sessionRef) ([]api.Message, error) {
	msgs, err := s.ws.GetAllSessionMessages(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	return apiconv.Messages(msgs)
}

func (s *Server) sessionMoveLeaf(ctx context.Context, _ *callContext, p leafParams) (empty, error) {
	return empty{}, s.ws.MoveLeaf(ctx, p.SessionID, p.LeafID)
}

func (s *Server) messageWriteMetadata(ctx context.Context, _ *callContext, p api.MetadataEntry) (empty, error) {
	params, err := apiconv.FromMetadataEntry(p)
	if err != nil {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: err.Error()}
	}
	return empty{}, s.ws.WriteMetadataEntry(ctx, p.SessionID, params)
}

func (s *Server) sessionRegenerateTitle(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.AgentRegenerateTitle(ctx, p.ID)
}

func (s *Server) sessionCompact(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.AgentSummarize(ctx, p.ID)
}

func (s *Server) sessionCarryResults(ctx context.Context, _ *callContext, p idRef) (leafResult, error) {
	leaf, err := s.ws.AgentCarryResults(ctx, p.ID)
	if err != nil {
		return leafResult{}, err
	}
	return leafResult{LeafID: leaf}, nil
}

func windowStart(prev message.Message, window []message.Message) []message.Message {
	for i, msg := range window[:(len(window)+1)/2] {
		if message.StartsTurn(prev, msg) {
			return window[i:]
		}
		if msg.Role != message.System {
			prev = msg
		}
	}
	for i, msg := range window {
		if msg.Role != message.Tool && msg.Role != message.System {
			return window[i:]
		}
	}
	return window
}

const (
	maxWindowToolOutput   = 4096
	maxWindowToolMetadata = 1024
	maxWindowToolInput    = 4096
	maxWindowInputField   = 512
)

func trimBulkyParts(msg message.Message) (message.Message, bool) {
	trimmed := false
	parts := slices.Clone(msg.Parts)
	for i, part := range parts {
		switch part := part.(type) {
		case message.ToolResult:
			if len(part.Content) > maxWindowToolOutput {
				cut := maxWindowToolOutput
				for !utf8.RuneStart(part.Content[cut]) {
					cut--
				}
				part.Content = part.Content[:cut]
				trimmed = true
			}
			if part.Data != "" {
				part.Data = ""
				trimmed = true
			}
			if len(part.Metadata) > maxWindowToolMetadata {
				part.Metadata = ""
				trimmed = true
			}
			parts[i] = part
		case message.ToolCall:
			if len(part.Input) > maxWindowToolInput {
				part.Input = trimInput(part.Input, wholeInputField[part.Name])
				parts[i] = part
				trimmed = true
			}
		}
	}
	msg.Parts = parts
	return msg, trimmed
}

var wholeInputField = map[string]string{agent.AskChiefToolName: "question"}

func trimInput(input, keep string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(input), &fields); err != nil || fields == nil {
		return "{}"
	}
	for key, raw := range fields {
		if key == keep || len(raw) <= maxWindowInputField {
			continue
		}
		switch raw[0] {
		case '"':
			var text string
			if json.Unmarshal(raw, &text) == nil && len(text) > maxWindowInputField {
				cut := maxWindowInputField
				for !utf8.RuneStart(text[cut]) {
					cut--
				}
				fields[key] = marshalUnescaped(text[:cut])
			}
		case '[':
			fields[key] = json.RawMessage("[]")
		case '{':
			fields[key] = json.RawMessage("{}")
		}
	}
	return strings.TrimSpace(string(marshalUnescaped(fields)))
}

func marshalUnescaped(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return json.RawMessage("{}")
	}
	return bytes.TrimSpace(buf.Bytes())
}
