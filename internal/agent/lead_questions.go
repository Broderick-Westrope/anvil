package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/google/uuid"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

const (
	AskChiefToolName        = "ask_chief"
	QuestionAnswerToolName  = "question_answer"
	QuestionProposeToolName = "question_propose"
	QuestionDismissToolName = "question_dismiss"
)

const (
	askChiefDescription        = "Ask the chief of staff a question: a decision or information you can't find yourself. Make it self-contained: the context, the options and your recommendation. It returns the question's ID at once; the answer arrives as a message at a later step, so keep working on anything that doesn't depend on it."
	questionAnswerDescription  = "Send the answer to a lead's question (id as in its notice, such as q3). A running lead reads it at its next step; a stopped one is resumed in the background with it. Use `task` with resume for messages that aren't answers."
	questionProposeDescription = "Store your proposed answer to a lead's question while the user decides. Show him the question and the proposal, then send what he approves or corrects with question_answer."
	questionDismissDescription = "Dismiss a lead's question that needs no answer, telling the lead why."
)

type askChiefParams struct {
	Question string `json:"question" description:"The self-contained question with its context and options and your recommendation"`
}

type questionAnswerParams struct {
	ID     string `json:"id" description:"The question's ID such as q3"`
	Text   string `json:"text" description:"The answer to send to the lead"`
	Reason string `json:"reason,omitempty" description:"Why you could answer without the user, for his record of what you settled; the lead isn't told"`
}

type questionProposeParams struct {
	ID     string `json:"id" description:"The question's ID such as q3"`
	Text   string `json:"text" description:"The answer you propose: it's stored for the user to approve or correct and isn't sent to the lead"`
	Reason string `json:"reason,omitempty" description:"Why the user should decide rather than you, for his record; the lead isn't told"`
}

type questionDismissParams struct {
	ID     string `json:"id" description:"The question's ID such as q3"`
	Reason string `json:"reason" description:"Why it needs no answer: the lead is told"`
}

// questionNoticeID is the ID a question's notice is queued under.
func questionNoticeID(id int64) string {
	return fmt.Sprintf("q%d", id)
}

// parseQuestionID reads a question ID given as q3 or 3.
func parseQuestionID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(raw), "q"), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%q is not a question ID such as q3", raw)
	}
	return id, nil
}

// questionNotice renders q's notice for the chief: a header naming the
// lead, its title and any command it was started on, then the question
// indented under it.
func questionNotice(q session.LeadQuestion) string {
	var b strings.Builder
	b.WriteString(jobevents.QuestionHeader(q.Handle, q.LeadTitle, q.Command, q.Interactive, q.ID))
	for line := range strings.SplitSeq(strings.TrimRight(q.Body, "\n"), "\n") {
		b.WriteString("\n")
		if line != "" {
			b.WriteString("  " + line)
		}
	}
	return b.String()
}

// ownQuestions are the lead questions this process asked whose notice
// hasn't reached the chief, and the answers it sent that are still in
// flight, by question ID with their send time. Recovery skips them: one
// may be between its insert and its queue, or its answer between
// BeginAnswer and its lead's lease. mu is held across each insert and its
// mark, and across recovery's listing, so recovery never sees a row of
// this process's before it's marked. Recovery forgets the ones settled
// since, and a return forgets its answer, so a return that failed is
// retried.
type ownQuestions struct {
	mu    sync.Mutex
	asked map[int64]struct{}
	sent  map[int64]sentAnswer
	// lastSentAt is the latest answer_sent_at this process stored, so
	// each delivery gets one of its own.
	lastSentAt int64
}

// sentAnswer is an answer or dismissal this process has in flight.
type sentAnswer struct {
	sentAt int64
	// onRead, when set, is the update the chief gets once the lead reads
	// it, such as of an answer the user typed.
	onRead *jobevents.ChildResult
}

// settle forgets d, returning what was sent, when it's still this
// process's answer in flight.
func (o *ownQuestions) settle(d questionDelivery) (sentAnswer, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	sent, ok := o.sent[d.id]
	if !ok || sent.sentAt != d.sentAt {
		return sentAnswer{}, false
	}
	delete(o.sent, d.id)
	return sent, true
}

// questionDelivery is one answer or dismissal sent to a lead: its
// question, and the answer_sent_at that tells it from a later one.
type questionDelivery struct {
	id, sentAt int64
}

// createQuestion asks the chief body from leadID, as this process's own.
func (c *coordinator) createQuestion(ctx context.Context, leadID, body string) (session.LeadQuestion, error) {
	c.own.mu.Lock()
	defer c.own.mu.Unlock()
	q, err := c.sessions.CreateQuestion(ctx, leadID, body, time.Now())
	if err != nil {
		return q, err
	}
	if c.own.asked == nil {
		c.own.asked = map[int64]struct{}{}
	}
	c.own.asked[q.ID] = struct{}{}
	return q, nil
}

// beginAnswer puts an answer or dismissal of question id in flight with
// begin, which stores it as sent at its argument, as this process's own,
// with onRead, if set, to queue once the lead reads it.
func (c *coordinator) beginAnswer(id int64, begin func(sentAt time.Time) error, onRead *jobevents.ChildResult) (questionDelivery, error) {
	c.own.mu.Lock()
	defer c.own.mu.Unlock()
	sentAt := max(time.Now().UnixMilli(), c.own.lastSentAt+1)
	if err := begin(time.UnixMilli(sentAt)); err != nil {
		return questionDelivery{}, err
	}
	c.own.lastSentAt = sentAt
	if c.own.sent == nil {
		c.own.sent = map[int64]sentAnswer{}
	}
	c.own.sent[id] = sentAnswer{sentAt: sentAt, onRead: onRead}
	return questionDelivery{id: id, sentAt: sentAt}, nil
}

// roleTools are the tools agentName's role adds at depth: ask_chief for a
// lead, the question tools for the chief.
func (c *coordinator) roleTools(agentName string, depth int) []fantasy.AgentTool {
	if !c.chiefMode() {
		return nil
	}
	switch {
	case c.isChief(agentName, depth):
		return []fantasy.AgentTool{c.questionAnswerTool(), c.questionProposeTool(), c.questionDismissTool()}
	case agentName == config.AgentLead:
		return []fantasy.AgentTool{c.askChiefTool()}
	}
	return nil
}

func (c *coordinator) askChiefTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(AskChiefToolName, askChiefDescription,
		func(ctx context.Context, params askChiefParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if strings.TrimSpace(params.Question) == "" {
				return fantasy.NewTextErrorResponse("question is required"), nil
			}
			q, err := c.createQuestion(ctx, tools.GetSessionFromContext(ctx), params.Question)
			if errors.Is(err, session.ErrNotALead) {
				return fantasy.NewTextErrorResponse("Only a lead can ask the chief."), nil
			}
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			c.publishQuestion(q)
			c.queueQuestion(q, true)
			return fantasy.NewTextResponse(fmt.Sprintf(
				"Asked the chief: question q%d. Its answer arrives as a message at a later step; keep working on anything that doesn't depend on it.", q.ID)), nil
		})
}

// queueQuestion queues q's notice for its chief. A recovered question
// doesn't wake the chief, since it may be old.
func (c *coordinator) queueQuestion(q session.LeadQuestion, wakes bool) {
	if c.jobEvents == nil {
		return
	}
	wake := jobevents.WakeNever
	if wakes {
		wake = jobevents.WakeFree
	}
	c.jobEvents.AddChildResult(jobevents.ChildResult{
		CallID: questionNoticeID(q.ID), Kind: jobevents.ResultQuestion, QuestionID: q.ID,
		SessionID: q.ChiefSessionID, Source: q.LeadSessionID, Text: questionNotice(q), Wake: wake,
	})
}

// chiefQuestion loads the question raw names for the chief in ctx's
// session, to change with text, the tool's field. It refuses with a
// *toolRefusal when text is empty or there's no such question.
func (c *coordinator) chiefQuestion(ctx context.Context, raw, field, text string) (session.LeadQuestion, error) {
	if strings.TrimSpace(text) == "" {
		return session.LeadQuestion{}, &toolRefusal{text: field + " is required"}
	}
	id, err := parseQuestionID(raw)
	if err != nil {
		return session.LeadQuestion{}, &toolRefusal{text: err.Error()}
	}
	q, err := c.sessions.GetQuestion(ctx, id)
	if errors.Is(err, session.ErrQuestionNotFound) || (err == nil && q.ChiefSessionID != tools.GetSessionFromContext(ctx)) {
		return session.LeadQuestion{}, &toolRefusal{text: fmt.Sprintf("No question q%d was asked of you.", id)}
	}
	return q, err
}

// questionRefusal says why a question change failed with err, or returns
// err when it's not a refusal.
func questionRefusal(q session.LeadQuestion, err error) (fantasy.ToolResponse, error) {
	var refused *resumeRefused
	switch {
	case errors.As(err, &refused):
		return refusedAsText(fantasy.ToolResponse{}, err)
	case errors.Is(err, session.ErrAnswerInFlight):
		return fantasy.NewTextErrorResponse(fmt.Sprintf("q%d is already answered, waiting for the lead to read it.", q.ID)), nil
	case errors.Is(err, session.ErrQuestionResolved):
		return fantasy.NewTextErrorResponse(fmt.Sprintf("q%d is already resolved; use `task` with resume to message lead %s.", q.ID, q.Handle)), nil
	}
	return refusalAsText(err)
}

func (c *coordinator) questionAnswerTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(QuestionAnswerToolName, questionAnswerDescription,
		func(ctx context.Context, params questionAnswerParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			q, err := c.chiefQuestion(ctx, params.ID, "text", params.Text)
			if err != nil {
				return questionRefusal(q, err)
			}
			resp, _, err := c.answerQuestion(ctx, q, false, params.Text, params.Reason, call.ID)
			if err != nil {
				return questionRefusal(q, err)
			}
			return resp, nil
		})
}

// answerQuestion sends text to q's lead as its answer from the chief, with
// reason as its verdict's, or the user when byUser, over the task tool's
// resume path, from the chief session and message in ctx, with the
// delivery it sent. Only the chief's answer can set the chief's verdict.
// The question
// stays open, with the answer in flight, until the lead's session
// persists the message; a send that's refused or fails returns the
// answer. A question that can't take an answer fails with
// session.ErrAnswerInFlight or ErrQuestionResolved.
func (c *coordinator) answerQuestion(ctx context.Context, q session.LeadQuestion, byUser bool, text, reason, toolCallID string) (fantasy.ToolResponse, questionDelivery, error) {
	var onRead *jobevents.ChildResult
	begin := func(sentAt time.Time) error { return c.sessions.BeginChiefAnswer(ctx, q.ID, text, reason, sentAt) }
	if byUser {
		onRead = userAnswerNotice(q, text)
		begin = func(sentAt time.Time) error { return c.sessions.BeginAnswer(ctx, q.ID, text, sentAt) }
	}
	delivery, err := c.beginAnswer(q.ID, begin, onRead)
	if err != nil {
		return fantasy.ToolResponse{}, delivery, err
	}
	c.publishQuestions(ctx, []int64{q.ID})
	who := "chief"
	if byUser {
		who = "user"
	}
	opts := resumeOptions{question: delivery, answeredByUser: byUser}
	resp, err := c.sendToLead(ctx, q, fmt.Sprintf("The %s answered your question q%d:\n\n%s", who, q.ID, text), opts, toolCallID)
	if err != nil || resp.IsError {
		// The tool's result says it wasn't sent.
		c.returnAnswer(ctx, delivery)
		return resp, delivery, err
	}
	resp.Content = fmt.Sprintf("Sent the answer to q%d.\n\n%s", q.ID, resp.Content)
	return resp, delivery, nil
}

// AnswerLeadQuestion implements Coordinator.
func (c *coordinator) AnswerLeadQuestion(ctx context.Context, id int64, text string) (int64, error) {
	if !c.chiefMode() {
		return 0, session.ErrChiefReadOnly
	}
	q, err := c.sessions.GetQuestion(ctx, id)
	if err != nil {
		return 0, err
	}
	if q.ChiefSessionID != c.chiefID() {
		return 0, fmt.Errorf("answer q%d: it was asked of another chief: %w", id, session.ErrQuestionNotFound)
	}
	// The answer has no tool call of its own, so it gets IDs of its own
	// for the resume's call row.
	messageID := "user-answer-" + uuid.NewString()
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, q.ChiefSessionID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, messageID)
	resp, delivery, err := c.answerQuestion(ctx, q, true, text, "", questionNoticeID(id))
	if err != nil {
		// A refused resume is typed, such as ErrLeadClosed.
		return 0, err
	}
	if resp.IsError {
		return 0, errors.New(resp.Content)
	}
	return delivery.sentAt, nil
}

// userAnswerNotice tells the chief, without waking it, of text, the answer
// the user typed to q.
func userAnswerNotice(q session.LeadQuestion, text string) *jobevents.ChildResult {
	var b strings.Builder
	fmt.Fprintf(&b, "- You answered q%d (lead %s):", q.ID, q.Handle)
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		b.WriteString("\n")
		if line != "" {
			b.WriteString("  " + line)
		}
	}
	return &jobevents.ChildResult{
		CallID: "answered-" + uuid.NewString(), Kind: jobevents.ResultUpdate, SessionID: q.ChiefSessionID, Source: q.LeadSessionID, Text: b.String(),
	}
}

// questionsRead hears that a lead read the answers and dismissals
// delivered: they're no longer this process's in flight, and the chief
// gets any update they were sent with.
func (c *coordinator) questionsRead(ctx context.Context, delivered []questionDelivery) {
	ids := make([]int64, 0, len(delivered))
	for _, d := range delivered {
		ids = append(ids, d.id)
		if sent, ok := c.own.settle(d); ok && sent.onRead != nil && c.jobEvents != nil {
			c.jobEvents.AddChildResult(*sent.onRead)
		}
	}
	c.publishQuestions(ctx, ids)
}

// leadSteersNotice returns what tells the chief, without waking it, of
// each message the user sent tc's lead, childID, once the lead has it; nil
// when tc isn't a lead's call.
func (c *coordinator) leadSteersNotice(tc *taskCall, childID string) func([]message.InjectionContent) {
	agentType := tc.params.AgentType
	if tc.params.Resume != nil {
		agentType = tc.params.Resume.AgentType
	}
	if agentType != config.AgentLead || !c.chiefMode() || c.jobEvents == nil {
		return nil
	}
	return func(steers []message.InjectionContent) {
		for _, steer := range steers {
			first, _, _ := strings.Cut(strings.TrimSpace(steer.Text), "\n")
			c.jobEvents.AddChildResult(jobevents.ChildResult{
				CallID: "messaged-" + uuid.NewString(), Kind: jobevents.ResultUpdate, SessionID: tc.params.SessionID, Source: childID,
				Text: fmt.Sprintf("- You messaged %s: %s", tc.handle, first),
			})
		}
	}
}

// sendToLead resumes q's lead with text and opts, as `task` with resume
// would.
func (c *coordinator) sendToLead(ctx context.Context, q session.LeadQuestion, text string, opts resumeOptions, toolCallID string) (fantasy.ToolResponse, error) {
	return c.resumeSubagent(ctx, config.AgentOrchestrator, chiefDepth, TaskParams{
		Prompt: text, Resume: q.Handle, Description: q.LeadTitle, RunInBackground: true,
	}, opts, fantasy.ToolCall{ID: toolCallID})
}

// returnAnswers takes back the answers and dismissals in deliveries that
// their lead never read, and tells the chief, without waking it, that each
// question it took back is open again, with the text of an answer the user
// typed, which nothing else keeps. Deliveries of no question are skipped.
func (c *coordinator) returnAnswers(ctx context.Context, deliveries []questionDelivery) {
	for _, d := range deliveries {
		q, byUser, returned := c.returnAnswer(ctx, d)
		if !returned || c.jobEvents == nil {
			continue
		}
		c.jobEvents.AddChildResult(jobevents.ChildResult{
			CallID: "returned-" + uuid.NewString(), Kind: jobevents.ResultUpdate, SessionID: q.ChiefSessionID, Source: q.LeadSessionID,
			Text: returnedAnswerNotice(q, byUser),
		})
	}
}

// returnedAnswerNotice tells the chief that q's answer, the user's when
// byUser, never reached its lead.
func returnedAnswerNotice(q session.LeadQuestion, byUser bool) string {
	if !byUser {
		what := "answer"
		if q.Dismissal {
			what = "dismissal"
		}
		return fmt.Sprintf("- q%d's %s never reached lead %s; it is open again.", q.ID, what, q.Handle)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- Your answer to q%d never reached lead %s; it is open again. Your answer was:", q.ID, q.Handle)
	for line := range strings.SplitSeq(strings.TrimRight(q.Answer, "\n"), "\n") {
		b.WriteString("\n")
		if line != "" {
			b.WriteString("  " + line)
		}
	}
	return b.String()
}

// returnAnswer takes back d while it's still the one in flight, and
// reports whether it did, with its question as it was and whether this
// process sent it as the user's answer. d is no longer this process's, so
// a return that fails is left to recovery.
func (c *coordinator) returnAnswer(ctx context.Context, d questionDelivery) (q session.LeadQuestion, byUser, returned bool) {
	if d.id == 0 {
		return session.LeadQuestion{}, false, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subagentCostTimeout)
	defer cancel()
	sent, _ := c.own.settle(d)
	byUser = sent.onRead != nil
	q, err := c.sessions.GetQuestion(ctx, d.id)
	if err != nil {
		slog.Warn("Failed to load an unread answer's question", "question", d.id, "error", err)
		return q, byUser, false
	}
	returned, err = c.sessions.ReturnAnswer(ctx, d.id, d.sentAt)
	if err != nil {
		slog.Warn("Failed to return an unread answer", "question", d.id, "error", err)
		return q, byUser, false
	}
	if returned {
		c.publishQuestion(q)
	}
	return q, byUser, returned
}

func (c *coordinator) questionProposeTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(QuestionProposeToolName, questionProposeDescription,
		func(ctx context.Context, params questionProposeParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			q, err := c.chiefQuestion(ctx, params.ID, "text", params.Text)
			if err != nil {
				return questionRefusal(q, err)
			}
			if err := c.sessions.ProposeAnswer(ctx, q.ID, params.Text, params.Reason); err != nil {
				return questionRefusal(q, err)
			}
			c.publishQuestions(ctx, []int64{q.ID})
			return fantasy.NewTextResponse(fmt.Sprintf(
				"Stored the proposal for q%d. Show the user the question and the proposal, then send what he approves or corrects with question_answer.", q.ID)), nil
		})
}

func (c *coordinator) questionDismissTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(QuestionDismissToolName, questionDismissDescription,
		func(ctx context.Context, params questionDismissParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			q, err := c.chiefQuestion(ctx, params.ID, "reason", params.Reason)
			if err != nil {
				return questionRefusal(q, err)
			}
			// In flight as answers are: dismissed once the lead reads it,
			// and returned when it never does.
			delivery, err := c.beginAnswer(q.ID, func(sentAt time.Time) error {
				return c.sessions.BeginDismissal(ctx, q.ID, params.Reason, sentAt)
			}, nil)
			if err != nil {
				return questionRefusal(q, err)
			}
			c.publishQuestions(ctx, []int64{q.ID})
			resp, err := refusedAsText(c.sendToLead(ctx, q, fmt.Sprintf("The chief dismissed your question q%d: %s", q.ID, params.Reason), resumeOptions{question: delivery}, call.ID))
			if err != nil || resp.IsError {
				c.returnAnswer(ctx, delivery)
			}
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			if resp.IsError {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("Couldn't tell lead %s, so q%d isn't dismissed: %s", q.Handle, q.ID, resp.Content)), nil
			}
			resp.Content = fmt.Sprintf("Sent the dismissal of q%d to lead %s; it's dismissed once the lead reads it.\n\n%s", q.ID, q.Handle, resp.Content)
			return resp, nil
		})
}

// createInjectionMessage persists injections as one subagent_injection
// message after parentID. The lead questions they answer or dismiss become
// answered or dismissed in the same transaction, so a crash can't split
// the two.
func (a *sessionAgent) createInjectionMessage(ctx context.Context, sessionID, parentID string, injections []message.InjectionContent) (message.Message, error) {
	params := message.CreateMessageParams{
		Role:            message.User,
		MessageType:     message.MessageTypeSubagentInjection,
		Parts:           message.InjectionParts(injections),
		ParentMessageID: parentID,
	}
	var answered []session.AnswerRead
	var delivered []questionDelivery
	for _, inj := range injections {
		if inj.QuestionID != 0 {
			answered = append(answered, session.AnswerRead{QuestionID: inj.QuestionID, SentAt: inj.QuestionSentAt})
			delivered = append(delivered, questionDelivery{id: inj.QuestionID, sentAt: inj.QuestionSentAt})
		}
	}
	if len(answered) == 0 {
		return a.messages.Create(ctx, sessionID, params)
	}
	msg, err := a.messages.CreateClaimed(ctx, sessionID, params, func(ctx context.Context, tx *sql.Tx) ([]message.ContentPart, error) {
		if err := a.sessions.MarkQuestionsRead(ctx, tx, answered, time.Now()); err != nil {
			return nil, err
		}
		return params.Parts, nil
	})
	if err == nil && a.onQuestionsRead != nil {
		a.onQuestionsRead(ctx, delivered)
	}
	return msg, err
}

// forgetSettled forgets the questions asked whose notice is no longer
// undelivered, and the answers no longer in flight. An answer with an
// update to send once read is kept for settle: its read commits before the
// agent reports it, so forgetting it here would lose the update. The
// caller holds mu.
func (o *ownQuestions) forgetSettled(undelivered, inFlight []session.LeadQuestion) {
	for id := range o.asked {
		if !slices.ContainsFunc(undelivered, func(q session.LeadQuestion) bool { return q.ID == id }) {
			delete(o.asked, id)
		}
	}
	for id, sent := range o.sent {
		if sent.onRead != nil {
			continue
		}
		if !slices.ContainsFunc(inFlight, func(q session.LeadQuestion) bool { return q.ID == id && q.AnswerSentAt == sent.sentAt }) {
			delete(o.sent, id)
		}
	}
}

// holdRecoveredWakes marks the questions ids, queued without a wake, as
// held, so the chief window shows them waiting on the user.
func (c *coordinator) holdRecoveredWakes(ctx context.Context, ids []int64) {
	if len(ids) == 0 {
		return
	}
	if err := c.sessions.HoldQuestionWakes(ctx, ids, time.Now()); err != nil {
		slog.Warn("Failed to record a held wake on recovered lead questions", "error", err)
		return
	}
	c.publishQuestions(ctx, ids)
}

// recoverQuestions, in the chief's process, queues every question of its
// chief session that another process asked whose notice hasn't arrived
// and isn't queued, such as one asked just before a crash or a reload.
// Recovered questions don't wake the chief, so they're marked held. It
// also returns answers another process left in flight, which no running
// call in their lead will ever read. It runs on every jobs heartbeat, not
// only at startup.
func (c *coordinator) recoverQuestions(ctx context.Context) {
	if !c.chiefMode() || c.jobEvents == nil {
		return
	}
	chiefID := c.chiefID()
	c.own.mu.Lock()
	undelivered, listErr := c.sessions.ListUndeliveredQuestions(ctx, chiefID)
	if listErr != nil {
		slog.Warn("Failed to list undelivered lead questions", "error", listErr)
	}
	inFlight, err := c.sessions.ListInFlightAnswers(ctx, chiefID)
	if err != nil {
		slog.Warn("Failed to list lead answers in flight", "error", err)
	}
	if listErr == nil && err == nil {
		c.own.forgetSettled(undelivered, inFlight)
	}
	undelivered = slices.DeleteFunc(undelivered, func(q session.LeadQuestion) bool {
		_, mine := c.own.asked[q.ID]
		return mine
	})
	inFlight = slices.DeleteFunc(inFlight, func(q session.LeadQuestion) bool {
		return c.own.sent[q.ID].sentAt == q.AnswerSentAt
	})
	c.own.mu.Unlock()
	var held []int64
	for _, q := range undelivered {
		if !c.jobEvents.HasChildResult(questionNoticeID(q.ID)) {
			c.queueQuestion(q, false)
			held = append(held, q.ID)
		}
	}
	c.holdRecoveredWakes(ctx, held)
	for _, q := range inFlight {
		if c.leases.get(q.LeadSessionID) == nil {
			c.returnAnswers(ctx, []questionDelivery{{id: q.ID, sentAt: q.AnswerSentAt}})
		}
	}
}
