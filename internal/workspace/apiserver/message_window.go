package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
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
	if p.CallID != "" && !slices.ContainsFunc(calls, func(call session.SubagentCall) bool { return call.ID == p.CallID }) {
		return api.Messages{}, &api.Error{Reason: api.ReasonBadRequest, Message: "call " + p.CallID + " isn't one of the session's runs"}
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
	notices := sync.OnceValues(func() ([]message.Message, error) {
		return s.app.Messages.ListByType(ctx, p.SessionID, message.MessageTypeJobEvent)
	})
	var runs runIndex
	if len(calls) > 0 {
		runs, err = s.messageRuns(ctx, branch, calls, injected, notices)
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
			if call.Name != agent.TaskToolName {
				continue
			}
			id := s.app.Sessions.CreateAgentToolSessionID(msg.ID, call.ID)
			tasks = append(tasks, api.LeadTask{ToolCallID: call.ID, CallID: id})
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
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
	asked := map[string]int{}
	for _, q := range questions {
		asked[q.Body]++
	}
	matched := map[int64]struct{}{}
	for _, call := range calls {
		matched[call.questionID] = struct{}{}
	}
	var asks []api.LeadAsk
	for _, call := range calls {
		i := slices.IndexFunc(questions, func(q session.LeadQuestion) bool {
			if call.questionID != 0 {
				return q.ID == call.questionID
			}
			_, taken := matched[q.ID]
			return !taken && q.Body == call.question && asked[q.Body] == 1
		})
		if i < 0 {
			continue
		}
		q := questions[i]
		matched[q.ID] = struct{}{}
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

func (s *Server) messageRuns(ctx context.Context, branch []string, calls []session.SubagentCall, injected, notices func() ([]message.Message, error)) (runIndex, error) {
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
			held := branch[at+1:]
			if end := slices.IndexFunc(held, func(id string) bool { return r.runOf[id] != call.ID }); end >= 0 {
				held = held[:end]
			}
			jobEvents, err := notices()
			if err != nil {
				return runIndex{}, err
			}
			for _, id := range held {
				i := slices.IndexFunc(jobEvents, func(msg message.Message) bool { return msg.ID == id })
				if i >= 0 {
					run.OpenerText = firstRunes(jobEvents[i].Content().Text, maxOpenerText)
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
		case message.ReasoningContent:
			parts[i] = message.ReasoningContent{ToolID: part.ToolID, StartedAt: part.StartedAt, FinishedAt: part.FinishedAt}
		case message.BinaryContent:
			part.Data = nil
			parts[i] = part
		}
	}
	msg.Parts = parts
	return msg, trimmed
}

var wholeInputField = map[string]string{agent.AskChiefToolName: "question"}

func trimInput(input, keep string) string {
	var fields map[string]json.RawMessage
	err := json.Unmarshal([]byte(input), &fields)
	if err != nil || fields == nil {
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
	err := enc.Encode(v)
	if err != nil {
		return json.RawMessage("{}")
	}
	return bytes.TrimSpace(buf.Bytes())
}
