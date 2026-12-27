package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// gatedModel replies "done" to every step. While gate is set, each step
// first signals started and waits for gate.
type gatedModel struct {
	mu      sync.Mutex
	prompts [][]fantasy.Message
	gate    chan struct{}
	started chan struct{}
	silent  bool
}

func (m *gatedModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	m.mu.Lock()
	m.prompts = append(m.prompts, cloneFantasyMessages(call.Prompt))
	gate, started := m.gate, m.started
	silent := m.silent
	m.mu.Unlock()
	if gate != nil {
		started <- struct{}{}
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	parts := []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeTextStart, ID: "text"},
		{Type: fantasy.StreamPartTypeTextDelta, ID: "text", Delta: "done"},
		{Type: fantasy.StreamPartTypeTextEnd, ID: "text"},
		{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop},
	}
	if silent {
		parts = parts[3:]
	}
	return iter.Seq[fantasy.StreamPart](func(yield func(fantasy.StreamPart) bool) {
		for _, part := range parts {
			if !yield(part) {
				return
			}
		}
	}), nil
}

func (m *gatedModel) Generate(context.Context, fantasy.Call) (*fantasy.Response, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *gatedModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *gatedModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *gatedModel) Provider() string { return "gated" }
func (m *gatedModel) Model() string    { return "gated" }

// hold makes later steps wait until the returned release is called.
func (m *gatedModel) hold() (started <-chan struct{}, release func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	gate, s := make(chan struct{}), make(chan struct{}, 10)
	m.gate, m.started = gate, s
	return s, sync.OnceFunc(func() {
		m.mu.Lock()
		m.gate = nil
		m.mu.Unlock()
		close(gate)
	})
}

// lastPrompt is the text of the last message of the last step.
func (m *gatedModel) lastPrompt() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.prompts) == 0 {
		return ""
	}
	last := m.prompts[len(m.prompts)-1]
	return textOf(last[len(last)-1])
}

func (m *gatedModel) allPrompts() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, prompt := range m.prompts {
		for _, msg := range prompt {
			b.WriteString(textOf(msg) + "\n")
		}
	}
	return b.String()
}

// leadQuestionFixture is a chief process with one stopped lead, "fix the
// leak", run by a real session agent.
type leadQuestionFixture struct {
	c         *coordinator
	env       fakeEnv
	store     *jobevents.Store
	owners    *jobOwners
	chief     session.Session
	leadModel *gatedModel
	leadID    string
	handle    string
	questions session.Service
}

func newLeadQuestionFixture(t *testing.T) *leadQuestionFixture {
	t.Helper()
	env := testEnv(t)
	c, _ := newReloadTestCoordinator(t, env, asChief)
	store, owners := newJobEventsStore()
	c.jobEvents = store
	c.lifetime = t.Context()
	c.endRowDelay = time.Millisecond
	WithBackgroundTasks(testInstanceID, func() bool { return true })(c)
	leadModel := &gatedModel{}
	m := Model{
		Model:      leadModel,
		CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000},
		ModelCfg:   config.SelectedModel{Provider: reloadTestProvider, Model: reloadTestModel},
	}
	c.agents.Set(config.AgentLead+"|3", NewSessionAgent(SessionAgentOptions{
		LargeModel: m, SmallModel: m, SystemPrompt: "lead", IsYolo: true, IsSubAgent: true,
		Sessions: env.sessions, Messages: env.messages, OnQuestionsChanged: c.publishQuestions,
		OnQuestionsRead: c.questionsRead, JobEvents: store,
	}))
	chief, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	c.cfg.Overrides().ChiefSessionID = chief.ID

	f := &leadQuestionFixture{
		c: c, env: env, store: store, owners: owners, chief: chief, leadModel: leadModel,
		questions: env.sessions,
	}
	f.handle, f.leadID = f.startLead(t, "fix it", "Fix the leak")
	return f
}

// startLead starts a lead briefed with prompt, waits for its first turn
// to finish and returns its handle and session ID.
func (f *leadQuestionFixture) startLead(t *testing.T, prompt, description string) (string, string) {
	t.Helper()
	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	resp := runChiefTask(t, task, f.chief.ID, chiefTaskParams{Prompt: prompt, Description: description, Label: description})
	require.False(t, resp.IsError, resp.Content)
	queuedResult(t, f.store, f.chief.ID)
	require.Eventually(t, func() bool { return f.c.background.count() == 0 }, 5*time.Second, time.Millisecond)
	handle := strings.TrimPrefix(subagentIDFooter.FindString(resp.Content), "\n\nsubagent_id: ")
	sub, err := f.env.sessions.GetSubagentByHandle(t.Context(), f.chief.ID, handle)
	require.NoError(t, err)
	return handle, sub.SessionID
}

var toolCallSeq = struct {
	sync.Mutex
	n int
}{}

// runTool runs tool from sessionID with input.
func runTool(t *testing.T, tool fantasy.AgentTool, sessionID string, input any) fantasy.ToolResponse {
	t.Helper()
	toolCallSeq.Lock()
	toolCallSeq.n++
	n := toolCallSeq.n
	toolCallSeq.Unlock()
	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, sessionID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, fmt.Sprintf("msg-%d", n))
	raw, err := json.Marshal(input)
	require.NoError(t, err)
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: fmt.Sprintf("call-%d", n), Name: tool.Info().Name, Input: string(raw)})
	require.NoError(t, err)
	return resp
}

func (f *leadQuestionFixture) roleTool(t *testing.T, agentName string, depth int, name string) fantasy.AgentTool {
	t.Helper()
	for _, tool := range f.c.roleTools(agentName, depth) {
		if tool.Info().Name == name {
			return tool
		}
	}
	t.Fatalf("no %s tool for %s at depth %d", name, agentName, depth)
	return nil
}

var askedID = regexp.MustCompile(`question q(\d+)`)

// ask asks the chief body from the lead and returns the question's ID.
func (f *leadQuestionFixture) ask(t *testing.T, body string) int64 {
	t.Helper()
	resp := runTool(t, f.roleTool(t, config.AgentLead, chiefDepth-1, AskChiefToolName), f.leadID, map[string]string{"question": body})
	require.False(t, resp.IsError, resp.Content)
	m := askedID.FindStringSubmatch(resp.Content)
	require.NotNil(t, m, resp.Content)
	id, err := strconv.ParseInt(m[1], 10, 64)
	require.NoError(t, err)
	return id
}

// chiefTool runs the chief's question tool name.
func (f *leadQuestionFixture) chiefTool(t *testing.T, name string, input map[string]string) fantasy.ToolResponse {
	t.Helper()
	return runTool(t, f.roleTool(t, config.AgentOrchestrator, chiefDepth, name), f.chief.ID, input)
}

func (f *leadQuestionFixture) beginAnswer(t *testing.T, id int64, text string, onRead *jobevents.ChildResult) (questionDelivery, error) {
	t.Helper()
	return f.c.beginAnswer(id, func(sentAt time.Time) error {
		return f.c.sessions.BeginAnswer(t.Context(), id, text, sentAt)
	}, onRead)
}

func (f *leadQuestionFixture) question(t *testing.T, id int64) session.LeadQuestion {
	t.Helper()
	q, err := f.questions.GetQuestion(t.Context(), id)
	require.NoError(t, err)
	return q
}

func (f *leadQuestionFixture) eventuallyState(t *testing.T, id int64, want session.QuestionState) {
	t.Helper()
	require.Eventually(t, func() bool { return f.question(t, id).State == want }, 5*time.Second, time.Millisecond)
}

// eventuallyIdle waits for every background call to end.
func (f *leadQuestionFixture) eventuallyIdle(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return f.c.background.count() == 0 }, 5*time.Second, time.Millisecond)
}

func TestAQuestionReachesTheChiefAndItsAnswerReachesTheLead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	id := f.ask(t, "Which branch?")

	chiefModel := &dispatchModel{}
	chief := jobEventsAgent(f.env, f.env.messages, chiefModel, f.store)
	_, err := chief.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: f.chief.ID, NonInteractive: true}, allowWake)
	require.NoError(t, err)
	prompts, _ := chiefModel.snapshot()
	require.Len(t, prompts, 1, "the question woke the chief")
	notice := textOf(prompts[0][len(prompts[0])-1])
	require.Contains(t, notice, jobevents.QuestionsTitle)
	require.Contains(t, notice, fmt.Sprintf("- Lead %s (\"Fix the leak\") asks, question q%d:\n  Which branch?", f.handle, id))
	require.NotZero(t, f.question(t, id).NotifiedAt)

	resp := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})
	require.False(t, resp.IsError, resp.Content)

	f.eventuallyState(t, id, session.QuestionAnswered)
	f.eventuallyIdle(t)
	require.Contains(t, f.leadModel.allPrompts(), fmt.Sprintf("q%d", id))
	require.Contains(t, f.leadModel.allPrompts(), "Use main.")
	call, err := f.env.sessions.GetSubagentCall(t.Context(), queuedResult(t, f.store, f.chief.ID).CallID)
	require.NoError(t, err)
	require.True(t, call.Background, "the answer resumed the lead as a background call")
}

func TestAnAskedQuestionsIDIsInItsResultsMetadata(t *testing.T) {
	f := newLeadQuestionFixture(t)

	resp := runTool(t, f.roleTool(t, config.AgentLead, chiefDepth-1, AskChiefToolName), f.leadID, map[string]string{"question": "Which branch?"})

	require.False(t, resp.IsError, resp.Content)
	id, err := strconv.ParseInt(askedID.FindStringSubmatch(resp.Content)[1], 10, 64)
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`{"question_id":%d}`, id), resp.Metadata)
}

func TestQuestionToolsBelongToTheirRoles(t *testing.T) {
	t.Parallel()
	names := func(ts []fantasy.AgentTool) []string {
		var out []string
		for _, tool := range ts {
			out = append(out, tool.Info().Name)
		}
		return out
	}
	chief, _ := newReloadTestCoordinator(t, testEnv(t), asChief)
	ordinary, _ := newReloadTestCoordinator(t, testEnv(t))

	tests := map[string]struct {
		c     *coordinator
		agent string
		depth int
		want  []string
	}{
		"the chief":             {c: chief, agent: config.AgentOrchestrator, depth: chiefDepth, want: []string{QuestionAskToolName, QuestionAnswerToolName, QuestionProposeToolName, QuestionDismissToolName}},
		"a lead":                {c: chief, agent: config.AgentLead, depth: chiefDepth - 1, want: []string{AskChiefToolName}},
		"a specialist":          {c: chief, agent: "fixer", depth: 2},
		"an ordinary top level": {c: ordinary, agent: config.AgentOrchestrator, depth: orchestratorDepth},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, names(tt.c.roleTools(tt.agent, tt.depth)))
		})
	}
}

func TestTheLeadAndChiefAgentsGetTheirQuestionTools(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), asChief)

	require.Contains(t, toolNames(c.getOrchestrator()), QuestionAnswerToolName)
	lead, err := c.getOrBuildAgent(t.Context(), config.AgentLead, chiefDepth-1, "")
	require.NoError(t, err)
	require.Contains(t, toolNames(lead), AskChiefToolName)
	require.NotContains(t, toolNames(lead), QuestionAnswerToolName)
}

func TestQuestionNoticeNamesTheLeadAndItsCommand(t *testing.T) {
	t.Parallel()
	q := session.LeadQuestion{ID: 7, Handle: "grill-plan", LeadTitle: "Grill plan", Body: "First?\n\nSecond line."}
	tests := map[string]struct {
		command     string
		interactive bool
		want        string
	}{
		"started on a brief":        {want: `- Lead grill-plan ("Grill plan") asks, question q7:`},
		"started on a command":      {command: "build", want: `- Lead grill-plan ("Grill plan", /build) asks, question q7:`},
		"on an interactive command": {command: "grill", interactive: true, want: `- Lead grill-plan ("Grill plan", /grill, interactive) asks, question q7:`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := q
			q.Command, q.Interactive = tt.command, tt.interactive
			require.Equal(t, tt.want+"\n  First?\n\n  Second line.", questionNotice(q))
		})
	}
}

func TestOnlyALeadCanAskTheChief(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	resp := runTool(t, f.roleTool(t, config.AgentLead, chiefDepth-1, AskChiefToolName), f.chief.ID, map[string]string{"question": "Why?"})

	require.True(t, resp.IsError)
	require.Equal(t, "Only a lead can ask the chief.", resp.Content)
}

func TestAQuestionAnotherProcessDeliveredIsDropped(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	tx, err := f.env.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = f.questions.ClaimQuestionNotices(t.Context(), tx, []int64{id}, time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	model := &dispatchModel{}
	chief := jobEventsAgent(f.env, f.env.messages, model, f.store)
	_, err = chief.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: f.chief.ID, NonInteractive: true}, allowWake)

	require.NoError(t, err)
	require.Zero(t, model.promptCount(), "nothing was left to deliver")
	require.False(t, f.store.HasChildResult(questionNoticeID(id)))
}

func TestARunningLeadGetsTheAnswerAsAFollowUp(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	started, release := f.leadModel.hold()
	defer release()
	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	resp := runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "keep going", Resume: f.handle, Description: "Fix the leak"})
	require.False(t, resp.IsError, resp.Content)
	<-started

	resp = f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": strconv.FormatInt(id, 10), "text": "Use main."})
	require.False(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "still running, so your message was queued")
	q := f.question(t, id)
	require.Equal(t, session.QuestionOpen, q.State, "open until the lead reads it")
	require.Equal(t, "Use main.", q.Answer)
	require.NotZero(t, q.AnswerSentAt)

	again := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": strconv.FormatInt(id, 10), "text": "Use dev."})
	require.True(t, again.IsError)
	require.Equal(t, fmt.Sprintf("q%d is already answered, waiting for the lead to read it.", id), again.Content)

	release()
	f.eventuallyState(t, id, session.QuestionAnswered)
	f.eventuallyIdle(t)
	require.Contains(t, f.leadModel.allPrompts(), "Use main.")
	require.NotContains(t, f.leadModel.allPrompts(), "Use dev.")
}

func TestAnAnswerToAFinishingLeadIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
	require.NoError(t, err)
	defer f.c.leases.release(lease)
	lease.finalise()

	start := time.Now()
	resp := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})

	require.Less(t, time.Since(start), followUpFinalisingWait, "it didn't wait for the call")
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "is finishing its call; retry once its result arrives")
	q := f.question(t, id)
	require.Equal(t, session.QuestionOpen, q.State)
	require.Empty(t, q.Answer, "a refused send leaves no answer in flight")
	require.Zero(t, q.AnswerSentAt)
}

func TestAFollowUpTheLeadNeverReadReopensTheQuestion(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
	require.NoError(t, err)

	resp := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})
	require.False(t, resp.IsError, resp.Content)
	require.NotZero(t, f.question(t, id).AnswerSentAt)

	tc := &taskCall{lease: lease}
	f.c.finaliseLease(t.Context(), tc, nil)
	f.c.leases.release(lease)

	q := f.question(t, id)
	require.Equal(t, session.QuestionOpen, q.State)
	require.Empty(t, q.Answer)
	require.Zero(t, q.AnswerSentAt)
	require.Len(t, tc.unreadFollowUps, 1, "the call's result still lists it")
}

func TestADismissalTheLeadNeverReadRestoresTheQuestion(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	qid := fmt.Sprintf("q%d", id)
	resp := f.chiefTool(t, QuestionProposeToolName, map[string]string{"id": qid, "text": "Use main."})
	require.False(t, resp.IsError, resp.Content)
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
	require.NoError(t, err)

	resp = f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": qid, "reason": "Not needed."})
	require.False(t, resp.IsError, resp.Content)
	require.True(t, f.question(t, id).Dismissal, "in flight until the lead reads it")

	tc := &taskCall{lease: lease}
	f.c.finaliseLease(t.Context(), tc, nil)
	f.c.leases.release(lease)

	q := f.question(t, id)
	require.Equal(t, session.QuestionProposed, q.State, "as it was before the dismissal")
	require.False(t, q.Dismissal)
	require.Zero(t, q.AnswerSentAt)
	require.Len(t, tc.unreadFollowUps, 1)
}

func TestAResumeThatFailsBeforeSavingItsMessageLeavesTheQuestionOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	failing := newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, &fantasy.ProviderError{StatusCode: 400, Title: "bad request"}
	})
	failing.model.ModelCfg.Model = reloadTestModel
	f.c.agents.Set(config.AgentLead+"|3", failing)

	resp := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})
	require.False(t, resp.IsError, resp.Content)
	f.eventuallyIdle(t)

	require.Eventually(t, func() bool { return f.question(t, id).AnswerSentAt == 0 }, 5*time.Second, time.Millisecond)
	require.Equal(t, session.QuestionOpen, f.question(t, id).State)
}

func TestProposingAndDismissingAQuestion(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	qid := fmt.Sprintf("q%d", id)

	resp := f.chiefTool(t, QuestionProposeToolName, map[string]string{"id": qid, "text": "Use main.", "reason": "Not sure which branch."})
	require.False(t, resp.IsError, resp.Content)
	q := f.question(t, id)
	require.Equal(t, session.QuestionProposed, q.State)
	require.Equal(t, "Use main.", q.Proposal)
	require.Equal(t, session.ChiefVerdictProposed, q.ChiefVerdict)
	require.Equal(t, "Not sure which branch.", q.ChiefReason)

	resp = f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": qid, "reason": "You found it yourself."})
	require.False(t, resp.IsError, resp.Content)
	f.eventuallyState(t, id, session.QuestionDismissed)
	f.eventuallyIdle(t)
	require.Contains(t, f.leadModel.allPrompts(), fmt.Sprintf("The chief dismissed your question %s: You found it yourself.", qid))
	require.Equal(t, session.ChiefVerdictProposed, f.question(t, id).ChiefVerdict, "the first action stays")

	resp = f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": qid, "text": "Use main."})
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "already resolved")
}

func TestTheChiefsAnswerOrDismissalIsItsVerdict(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		tool        string
		input       map[string]string
		wantVerdict session.ChiefVerdict
		wantReason  string
		wantState   session.QuestionState
	}{
		"answered with a reason": {
			tool: QuestionAnswerToolName, input: map[string]string{"text": "Use main.", "reason": "The plan says main."},
			wantVerdict: session.ChiefVerdictAnswered, wantReason: "The plan says main.", wantState: session.QuestionAnswered,
		},
		"answered without one": {
			tool: QuestionAnswerToolName, input: map[string]string{"text": "Use main."},
			wantVerdict: session.ChiefVerdictAnswered, wantState: session.QuestionAnswered,
		},
		"dismissed": {
			tool: QuestionDismissToolName, input: map[string]string{"reason": "You found it yourself."},
			wantVerdict: session.ChiefVerdictDismissed, wantReason: "You found it yourself.", wantState: session.QuestionDismissed,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			id := f.ask(t, "Which branch?")
			tc.input["id"] = fmt.Sprintf("q%d", id)

			resp := f.chiefTool(t, tc.tool, tc.input)

			require.False(t, resp.IsError, resp.Content)
			f.eventuallyState(t, id, tc.wantState)
			f.eventuallyIdle(t)
			q := f.question(t, id)
			require.Equal(t, tc.wantVerdict, q.ChiefVerdict)
			require.Equal(t, tc.wantReason, q.ChiefReason)
		})
	}
}

func TestADismissalTheLeadCantReceiveLeavesTheQuestionOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	markLeadClosed(t, f.env, f.leadID, time.Now())

	resp := f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "reason": "Not needed."})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "is closed and can't be resumed")
	q := f.question(t, id)
	require.Equal(t, session.QuestionOpen, q.State)
	require.Zero(t, q.ResolvedAt)
	require.Zero(t, q.AnswerSentAt, "the dismissal was taken back")
	require.False(t, q.Dismissal)
}

func TestAnAnswerTheLeadCantReceiveLeavesTheQuestionOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	markLeadClosed(t, f.env, f.leadID, time.Now())

	resp := f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "is closed and can't be resumed")
	q := f.question(t, id)
	require.Equal(t, session.QuestionOpen, q.State)
	require.Zero(t, q.AnswerSentAt, "the answer was taken back")
}

func TestDismissingAQuestionWithAnAnswerInFlightSendsNothing(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	require.NoError(t, f.questions.BeginAnswer(t.Context(), id, "Use main.", time.Now()))

	resp := f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "reason": "Not needed."})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "already answered, waiting for the lead to read it")
	f.eventuallyIdle(t)
	require.NotContains(t, f.leadModel.allPrompts(), "Not needed.")
}

func TestQuestionToolsRefuseQuestionsTheyCantFind(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	other, err := f.env.sessions.Create(t.Context(), "Other", t.TempDir())
	require.NoError(t, err)

	tests := map[string]struct {
		session string
		id      string
		text    string
		want    string
	}{
		"not a question ID":        {session: f.chief.ID, id: "branch", text: "x", want: `"branch" is not a question ID such as q3`},
		"question zero":            {session: f.chief.ID, id: "q0", text: "x", want: `"q0" is not a question ID such as q3`},
		"an unknown question":      {session: f.chief.ID, id: "q999", text: "x", want: "No question q999 was asked of you."},
		"another chief's question": {session: other.ID, id: fmt.Sprintf("q%d", id), text: "x", want: fmt.Sprintf("No question q%d was asked of you.", id)},
		"no answer":                {session: f.chief.ID, id: fmt.Sprintf("q%d", id), text: " ", want: "text is required"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := runTool(t, f.roleTool(t, config.AgentOrchestrator, chiefDepth, QuestionAnswerToolName), tt.session, map[string]string{"id": tt.id, "text": tt.text})
			require.True(t, resp.IsError)
			require.Equal(t, tt.want, resp.Content)
		})
	}
}

func TestTheChiefRecoversUndeliveredQuestionsWithoutWaking(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	queued := f.ask(t, "Queued already?")
	q, err := f.questions.CreateQuestion(t.Context(), f.leadID, "Lost in a crash?", time.Now().Add(-time.Minute))
	require.NoError(t, err)

	f.c.AdoptBackgroundCalls(t.Context())
	f.c.AdoptBackgroundCalls(t.Context())

	results, _, _ := f.store.ClaimNotices(f.chief.ID, 5, nil)
	require.Len(t, results, 2, "each question once")
	require.Equal(t, questionNoticeID(queued), results[0].CallID)
	require.Equal(t, jobevents.WakeFree, results[0].Wake)
	require.Equal(t, questionNoticeID(q.ID), results[1].CallID)
	require.Equal(t, jobevents.WakeNever, results[1].Wake, "a recovered question waits for the next turn or wake")
	require.Contains(t, results[1].Text, "Lost in a crash?")
}

func TestTheChiefRecoversAQuestionAnotherProcessAskedInItsFirstSecond(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	q, err := f.questions.CreateQuestion(t.Context(), f.leadID, "Asked before the reload?", time.Now())
	require.NoError(t, err)

	f.c.AdoptBackgroundCalls(t.Context())

	results, _, _ := f.store.ClaimNotices(f.chief.ID, 5, nil)
	require.Len(t, results, 1)
	require.Equal(t, questionNoticeID(q.ID), results[0].CallID)
	require.Equal(t, jobevents.WakeNever, results[0].Wake)
}

func TestAHeartbeatBetweenAskingAndQueueingLeavesTheQuestionWaking(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	q, err := f.c.createQuestion(t.Context(), f.leadID, "Which branch?")
	require.NoError(t, err)

	f.c.AdoptBackgroundCalls(t.Context())
	f.c.queueQuestion(q, true)

	results, _, _ := f.store.ClaimNotices(f.chief.ID, 5, nil)
	require.Len(t, results, 1)
	require.Equal(t, jobevents.WakeFree, results[0].Wake, "the heartbeat left this process's question to ask_chief")
}

func TestTheChiefReturnsOnlyAnswersAnEarlierProcessLeftInFlight(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	old := f.ask(t, "Old?")
	recent := f.ask(t, "Recent?")
	mine := f.ask(t, "Mine?")
	require.NoError(t, f.questions.BeginAnswer(t.Context(), old, "a", time.Now().Add(-time.Hour)))
	require.NoError(t, f.questions.BeginAnswer(t.Context(), recent, "b", time.Now()))
	_, err := f.beginAnswer(t, mine, "c", nil)
	require.NoError(t, err)

	f.c.AdoptBackgroundCalls(t.Context())

	require.Zero(t, f.question(t, old).AnswerSentAt)
	require.Zero(t, f.question(t, recent).AnswerSentAt, "an answer sent in this process's first second still returns")
	require.NotZero(t, f.question(t, mine).AnswerSentAt, "a heartbeat between this process's BeginAnswer and its lease leaves the answer in flight")
}

func TestOtherProcessesLeaveTheChiefsNoticesAlone(t *testing.T) {
	t.Parallel()
	c, env, parent, store := newBackgroundCoordinator(t)
	chief, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	markChief(t, env, chief.ID)
	lead := newTestChild(t, env, chief.ID)
	_, err = env.sessions.CreateLeadSubagent(t.Context(), session.Subagent{
		SessionID: lead, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: config.AgentLead, Depth: 3,
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead + "-start", SessionID: lead, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	_, err = env.sessions.CreateQuestion(t.Context(), lead, "Which branch?", time.Now())
	require.NoError(t, err)
	chiefCall := finishedBackgroundCall(t, env, chief.ID, "msg-1$$chief-call", "- Subagent x completed:\n  done")
	otherCall := finishedBackgroundCall(t, env, parent.ID, "msg-1$$other-call", "- Subagent y completed:\n  done")

	c.AdoptBackgroundCalls(t.Context())

	results, _, _ := store.ClaimNotices(chief.ID, 5, nil)
	require.Empty(t, results, "neither the chief's background result nor its question")
	require.False(t, store.HasChildResult(chiefCall))
	require.True(t, store.HasChildResult(otherCall), "other sessions' results are adopted as before")
}

func TestTheChiefsProcessAdoptsOnlyTheChiefsCalls(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	other, err := f.env.sessions.Create(t.Context(), "Other", t.TempDir())
	require.NoError(t, err)
	chiefCall := finishedBackgroundCall(t, f.env, f.chief.ID, "msg-1$$chief-call", "- Subagent x completed:\n  done")
	leadCall := finishedBackgroundCall(t, f.env, f.leadID, "msg-1$$lead-call", "- Subagent y completed:\n  done")
	otherCall := finishedBackgroundCall(t, f.env, other.ID, "msg-1$$other-call", "- Subagent z completed:\n  done")

	f.c.AdoptBackgroundCalls(t.Context())

	require.True(t, f.store.HasChildResult(chiefCall))
	require.True(t, f.store.HasChildResult(leadCall), "a lead's calls are the chief's process's")
	require.False(t, f.store.HasChildResult(otherCall), "the chief's process never runs another top-level session")
}

func TestTheUserAnswersAQuestionFromTheLead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	f.store.SettleChildResults([]string{questionNoticeID(id)})

	sentAt, err := f.c.AnswerLeadQuestion(t.Context(), id, "Use main.")
	require.NoError(t, err)

	f.eventuallyState(t, id, session.QuestionAnswered)
	f.eventuallyIdle(t)
	require.Equal(t, sentAt, f.question(t, id).AnswerSentAt, "it returns the send time the lead read")
	require.Equal(t, session.ChiefVerdictNone, f.question(t, id).ChiefVerdict, "the user's answer isn't the chief's")
	require.Contains(t, f.leadModel.allPrompts(), fmt.Sprintf("The user answered your question q%d:\n\nUse main.", id))
	results, _, _ := f.store.ClaimNotices(f.chief.ID, 5, nil)
	var update jobevents.ChildResult
	for _, r := range results {
		if r.Kind == jobevents.ResultUpdate {
			update = r
		}
	}
	require.Equal(t, fmt.Sprintf("- You answered q%d (lead %s):\n  Use main.", id, f.handle), update.Text)
	require.Equal(t, jobevents.WakeNever, update.Wake, "the chief hears of it at its next turn")

	_, err = f.c.AnswerLeadQuestion(t.Context(), id, "Use dev.")
	require.ErrorContains(t, err, "already resolved")
}

func TestOnlyTheChiefsProcessAnswersForTheUser(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t))

	_, err := c.AnswerLeadQuestion(t.Context(), 1, "Use main.")
	require.ErrorIs(t, err, session.ErrChiefReadOnly)
}

func TestAnAgentWithNoReadCallbackStillMarksAnswersRead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	delivery, err := f.beginAnswer(t, id, "Use main.", nil)
	require.NoError(t, err)
	a := testSessionAgent(f.env, &scriptedModel{}, &scriptedModel{}, "lead").(*sessionAgent)

	_, err = a.createInjectionMessage(t.Context(), f.leadID, "", []message.InjectionContent{{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "Use main.",
		QuestionID: id, QuestionSentAt: delivery.sentAt,
	}})

	require.NoError(t, err)
	require.Equal(t, session.QuestionAnswered, f.question(t, id).State)
}

func TestADismissalWhoseResumeFailsBeforeSavingLeavesTheQuestionOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	failing := newMockAgent(reloadTestProvider, 1000, func(context.Context, SessionAgentCall) (*fantasy.AgentResult, error) {
		return nil, &fantasy.ProviderError{StatusCode: 400, Title: "bad request"}
	})
	failing.model.ModelCfg.Model = reloadTestModel
	f.c.agents.Set(config.AgentLead+"|3", failing)

	resp := f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "reason": "Not needed."})
	require.False(t, resp.IsError, resp.Content)
	f.eventuallyIdle(t)

	require.Eventually(t, func() bool { return f.question(t, id).AnswerSentAt == 0 }, 5*time.Second, time.Millisecond)
	q := f.question(t, id)
	require.Equal(t, session.QuestionOpen, q.State, "the lead never read the dismissal")
	require.Zero(t, q.ResolvedAt)
}

func TestAStoppedLeadsDismissalIsDismissedOnceItsResumeIsSaved(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")

	resp := f.chiefTool(t, QuestionDismissToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "reason": "Not needed."})
	require.False(t, resp.IsError, resp.Content)

	f.eventuallyState(t, id, session.QuestionDismissed)
	f.eventuallyIdle(t)
	q := f.question(t, id)
	require.True(t, q.Dismissal)
	require.Equal(t, "Not needed.", q.Answer, "the reason the lead read")
}

func TestTheChiefReturnsADismissalAnEarlierProcessLeftUnread(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	require.NoError(t, f.questions.BeginDismissal(t.Context(), id, "Not needed.", time.Now()))

	f.c.AdoptBackgroundCalls(t.Context())

	q := f.question(t, id)
	require.Equal(t, session.QuestionOpen, q.State)
	require.Zero(t, q.AnswerSentAt)
	require.False(t, q.Dismissal)
}

func TestAStaleReturnLeavesALaterAnswerInFlight(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	first, err := f.beginAnswer(t, id, "Use main.", nil)
	require.NoError(t, err)
	f.c.returnAnswers(t.Context(), []questionDelivery{first})
	second, err := f.beginAnswer(t, id, "Use dev.", nil)
	require.NoError(t, err)
	require.Greater(t, second.sentAt, first.sentAt, "each delivery is told apart")
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "first-call", func(error) {})
	require.NoError(t, err)

	// The first answer's call ends after the second answer was sent.
	f.c.finaliseLease(t.Context(), &taskCall{lease: lease, params: subAgentParams{resumeOptions: resumeOptions{question: first}}}, nil)
	f.c.leases.release(lease)

	q := f.question(t, id)
	require.Equal(t, "Use dev.", q.Answer)
	require.Equal(t, second.sentAt, q.AnswerSentAt)
	f.c.own.mu.Lock()
	defer f.c.own.mu.Unlock()
	require.Equal(t, second.sentAt, f.c.own.sent[id].sentAt, "the later answer is still this process's in flight")
}

func TestADeliverySentBehindTheClockStillComesAfterTheLast(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	last := time.Now().Add(time.Hour).UnixMilli()
	f.c.own.mu.Lock()
	f.c.own.lastSentAt = last
	f.c.own.mu.Unlock()

	delivery, err := f.beginAnswer(t, id, "Use main.", nil)
	require.NoError(t, err)
	require.Equal(t, last+1, delivery.sentAt)
	require.Equal(t, last+1, f.question(t, id).AnswerSentAt)
}

// failingReturns fails the next return of an answer once armed.
type failingReturns struct {
	session.Service
	armed atomic.Bool
}

func (f *failingReturns) ReturnAnswer(ctx context.Context, id, sentAt int64) (bool, error) {
	if f.armed.CompareAndSwap(true, false) {
		return false, errors.New("database is locked")
	}
	return f.Service.ReturnAnswer(ctx, id, sentAt)
}

func TestRecoveryRetriesAnAnswerThisProcessFailedToReturn(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	delivery, err := f.beginAnswer(t, id, "Use main.", nil)
	require.NoError(t, err)
	failing := &failingReturns{Service: f.env.sessions}
	failing.armed.Store(true)
	f.c.sessions = failing

	f.c.returnAnswers(t.Context(), []questionDelivery{delivery})
	require.NotZero(t, f.question(t, id).AnswerSentAt, "the return failed")
	f.c.AdoptBackgroundCalls(t.Context())

	require.Zero(t, f.question(t, id).AnswerSentAt, "the heartbeat returned it")
}

func TestThisProcessForgetsQuestionsOnceTheyAreSettled(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	asked := f.ask(t, "Which branch?")
	answered := f.ask(t, "Which PR?")
	tx, err := f.env.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = f.questions.ClaimQuestionNotices(t.Context(), tx, []int64{asked, answered}, time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	delivery, err := f.beginAnswer(t, answered, "That one.", nil)
	require.NoError(t, err)
	f.c.returnAnswers(t.Context(), []questionDelivery{delivery})

	f.c.AdoptBackgroundCalls(t.Context())

	f.c.own.mu.Lock()
	defer f.c.own.mu.Unlock()
	require.Empty(t, f.c.own.asked, "both notices reached the chief")
	require.Empty(t, f.c.own.sent, "the answer came back")
}

func TestForgetSettledKeepsWhatsStillUndeliveredOrInFlight(t *testing.T) {
	t.Parallel()
	onRead := &jobevents.ChildResult{Text: "- You answered q1"}
	// Map order is random: repeating puts q1 before the others at least once.
	for range 20 {
		o := &ownQuestions{
			asked: map[int64]struct{}{7: {}, 8: {}},
			sent: map[int64]sentAnswer{
				1: {sentAt: 10, onRead: onRead}, 2: {sentAt: 20}, 3: {sentAt: 30}, 4: {sentAt: 40}, 5: {sentAt: 50},
			},
		}
		undelivered := []session.LeadQuestion{{ID: 7}}
		inFlight := []session.LeadQuestion{{ID: 3, AnswerSentAt: 30}, {ID: 4, AnswerSentAt: 41}, {ID: 6, AnswerSentAt: 50}}

		o.forgetSettled(undelivered, inFlight)

		require.Equal(t, map[int64]struct{}{7: {}}, o.asked)
		require.Equal(t, map[int64]sentAnswer{1: {sentAt: 10, onRead: onRead}, 3: {sentAt: 30}}, o.sent,
			"q1 waits for its update, q3 is in flight, q4's later answer isn't this one")
	}
}

// unlistableAnswers fails to list the answers in flight.
type unlistableAnswers struct{ session.Service }

func (unlistableAnswers) ListInFlightAnswers(context.Context, string) ([]session.LeadQuestion, error) {
	return nil, errors.New("database is locked")
}

func TestARecoveryThatCantListAnswersForgetsNothing(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	_, err := f.beginAnswer(t, id, "Use main.", nil)
	require.NoError(t, err)
	f.c.sessions = unlistableAnswers{f.env.sessions}

	f.c.recoverQuestions(t.Context())

	f.c.own.mu.Lock()
	defer f.c.own.mu.Unlock()
	require.Contains(t, f.c.own.sent, id, "the answer may still be in flight")
}

// updateTexts are the texts of the update notices queued for sessionID,
// none of which wakes it.
func updateTexts(t *testing.T, store *jobevents.Store, sessionID string) []string {
	t.Helper()
	var texts []string
	for _, r := range updatesFor(store, sessionID) {
		require.Equal(t, jobevents.WakeNever, r.Wake)
		texts = append(texts, r.Text)
	}
	return texts
}

func TestTheChiefHearsOfAnAnswerThatNeverReachedTheLead(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		tool, field, what string
	}{
		"an answer":   {tool: QuestionAnswerToolName, field: "text", what: "answer"},
		"a dismissal": {tool: QuestionDismissToolName, field: "reason", what: "dismissal"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			id := f.ask(t, "Which branch?")
			f.store.SettleChildResults([]string{questionNoticeID(id)})
			lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
			require.NoError(t, err)
			resp := f.chiefTool(t, tt.tool, map[string]string{"id": fmt.Sprintf("q%d", id), tt.field: "Use main."})
			require.False(t, resp.IsError, resp.Content)

			tc := &taskCall{lease: lease}
			f.c.finaliseLease(t.Context(), tc, nil)
			f.c.finaliseLease(t.Context(), tc, nil)
			f.c.leases.release(lease)

			require.Equal(t, []string{fmt.Sprintf("- q%d's %s never reached lead %s; it is open again.", id, tt.what, f.handle)},
				updateTexts(t, f.store, f.chief.ID), "once, for the return that changed it")
		})
	}
}

func TestTheChiefKeepsTheUsersAnswerThatNeverReachedTheLead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	f.store.SettleChildResults([]string{questionNoticeID(id)})
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
	require.NoError(t, err)
	_, err = f.c.AnswerLeadQuestion(t.Context(), id, "Use main.\nThen rebase.")
	require.NoError(t, err)

	f.c.finaliseLease(t.Context(), &taskCall{lease: lease}, nil)
	f.c.leases.release(lease)

	require.Equal(t, []string{fmt.Sprintf(
		"- Your answer to q%d never reached lead %s; it is open again. Your answer was:\n  Use main.\n  Then rebase.", id, f.handle)},
		updateTexts(t, f.store, f.chief.ID))
	require.Zero(t, f.question(t, id).AnswerSentAt)
}

func TestTheChiefHearsOfTheUsersAnswerOnceTheLeadReadsIt(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	f.store.SettleChildResults([]string{questionNoticeID(id)})
	release := runningLead(t, f)
	defer release()

	_, err := f.c.AnswerLeadQuestion(t.Context(), id, "Use main.")
	require.NoError(t, err)
	require.Empty(t, updateTexts(t, f.store, f.chief.ID), "the lead hasn't read it")

	release()
	f.eventuallyState(t, id, session.QuestionAnswered)
	f.eventuallyIdle(t)
	require.Equal(t, []string{fmt.Sprintf("- You answered q%d (lead %s):\n  Use main.", id, f.handle)}, updateTexts(t, f.store, f.chief.ID))
}

func TestTheUsersAnswerIsRefusedWithATypedError(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		setup func(t *testing.T, f *leadQuestionFixture, id int64)
		want  error
	}{
		"an answer in flight": {
			setup: func(t *testing.T, f *leadQuestionFixture, id int64) {
				require.NoError(t, f.questions.BeginAnswer(t.Context(), id, "Use dev.", time.Now()))
			},
			want: session.ErrAnswerInFlight,
		},
		"a resolved question": {
			setup: func(t *testing.T, f *leadQuestionFixture, id int64) {
				sentAt := time.Now()
				require.NoError(t, f.questions.BeginAnswer(t.Context(), id, "Use dev.", sentAt))
				tx, err := f.env.conn.BeginTx(t.Context(), nil)
				require.NoError(t, err)
				read := []session.AnswerRead{{QuestionID: id, SentAt: sentAt.UnixMilli()}}
				require.NoError(t, f.questions.MarkQuestionsRead(t.Context(), tx, read, time.Now()))
				require.NoError(t, tx.Commit())
			},
			want: session.ErrQuestionResolved,
		},
		"a finishing lead": {
			setup: func(t *testing.T, f *leadQuestionFixture, id int64) {
				lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
				require.NoError(t, err)
				t.Cleanup(func() { f.c.leases.release(lease) })
				lease.finalise()
			},
			want: ErrLeadFinishing,
		},
		"a closed lead": {
			setup: func(t *testing.T, f *leadQuestionFixture, id int64) {
				markLeadClosed(t, f.env, f.leadID, time.Now())
			},
			want: ErrLeadClosed,
		},
		"another chief's question": {
			setup: func(t *testing.T, f *leadQuestionFixture, id int64) {
				fresh, err := f.env.sessions.Create(t.Context(), "Fresh chief", t.TempDir())
				require.NoError(t, err)
				f.c.cfg.Overrides().ChiefSessionID = fresh.ID
			},
			want: session.ErrQuestionNotFound,
		},
		"a lead another process runs": {
			setup: func(t *testing.T, f *leadQuestionFixture, id int64) {
				require.NoError(t, f.env.sessions.CreateSubagentCall(t.Context(), session.SubagentCall{
					ID: "msg-9$$elsewhere", SessionID: f.leadID, Kind: session.SubagentCallResume, Background: true,
					State: session.SubagentCallRunning, InstanceID: "other", Pid: os.Getppid(),
				}))
			},
			want: ErrRunningElsewhere,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			id := f.ask(t, "Which branch?")
			tt.setup(t, f, id)

			_, err := f.c.AnswerLeadQuestion(t.Context(), id, "Use main.")

			require.ErrorIs(t, err, tt.want)
			require.NotContains(t, err.Error(), "subagent_id", "it's for the user, not the model")
		})
	}
}

func TestARecoveryBetweenTheAnswersReadAndItsCallbackKeepsTheUsersNotice(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	f.store.SettleChildResults([]string{questionNoticeID(id)})
	q := f.question(t, id)
	delivery, err := f.beginAnswer(t, id, "Use main.", userAnswerNotice(q, "Use main."))
	require.NoError(t, err)
	tx, err := f.env.conn.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	read := []session.AnswerRead{{QuestionID: id, SentAt: delivery.sentAt}}
	require.NoError(t, f.questions.MarkQuestionsRead(t.Context(), tx, read, time.Now()))
	require.NoError(t, tx.Commit())

	// The heartbeat runs after the answer's message commits and before
	// the agent tells the coordinator it was read.
	f.c.AdoptBackgroundCalls(t.Context())
	f.c.questionsRead(t.Context(), []questionDelivery{delivery})

	require.Equal(t, []string{fmt.Sprintf("- You answered q%d (lead %s):\n  Use main.", id, f.handle)}, updateTexts(t, f.store, f.chief.ID))
}

func TestARecoveredQuestionIsMarkedHeldSoItNeedsTheUser(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	events := f.c.SubscribeLeadQuestions(t.Context())
	q, err := f.questions.CreateQuestion(t.Context(), f.leadID, "Lost in a crash?", time.Now().Add(-time.Minute))
	require.NoError(t, err)

	f.c.AdoptBackgroundCalls(t.Context())

	require.NotZero(t, f.question(t, q.ID).WakeHeldAt, "the chief won't be woken for it")
	require.Equal(t, session.WakeHeldRestart, f.question(t, q.ID).WakeHeldReason)
	require.Equal(t, q.ID, nextEvent(t, events).Payload.QuestionID)
}

// unreadableLeads fails to look up leads.
type unreadableLeads struct{ session.Service }

func (unreadableLeads) GetLead(context.Context, string) (session.Lead, bool, error) {
	return session.Lead{}, false, errors.New("database is locked")
}

func TestAResumeIsRefusedWhenTheLeadCantBeLookedUp(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	markLeadClosed(t, f.env, f.leadID, time.Now())
	f.c.sessions = unreadableLeads{f.env.sessions}
	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)

	resp := runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "go on", Resume: f.handle, Description: "Fix the leak", RunInBackground: true})

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, "database is locked")
	require.Zero(t, f.c.background.count(), "nothing was resumed")
}

// Not parallel: it captures the default logger.
func TestTheChiefsLookupsLogNothingWhenTheySucceed(t *testing.T) {
	f := newLeadQuestionFixture(t)
	f.ask(t, "Which branch?")
	logs := captureLogs(t)

	f.c.loadChiefCommands(nil)
	f.c.leadStartedOn(t.Context(), f.leadID)
	f.c.recoverQuestions(t.Context())

	require.NotContains(t, logs.String(), "level=WARN")
}

func TestRecoveringQuestionsWithoutANoticeQueueDoesNothing(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	q, err := f.questions.CreateQuestion(t.Context(), f.leadID, "Asked by another process", time.Now())
	require.NoError(t, err)
	id := q.ID
	f.c.jobEvents = nil

	require.NotPanics(t, func() { f.c.recoverQuestions(t.Context()) })
	require.Zero(t, f.question(t, id).WakeHeldAt)
}

// questionInjections returns the injections in the lead's messages that
// deliver an answer or dismissal of question id.
func (f *leadQuestionFixture) questionInjections(t *testing.T, id int64) []message.InjectionContent {
	t.Helper()
	msgs, err := f.env.messages.List(t.Context(), f.leadID)
	require.NoError(t, err)
	var found []message.InjectionContent
	for _, msg := range msgs {
		for _, inj := range msg.Injections() {
			if inj.QuestionID == id {
				found = append(found, inj)
			}
		}
	}
	return found
}

type questionVerdict struct {
	tool          string
	input         map[string]string
	byUser        bool
	wantDismissed bool
	wantAnswer    string
}

// send delivers the verdict on q id from the chief's tool, or as the
// user's answer when byUser, and returns the reply's text.
func (v questionVerdict) send(t *testing.T, f *leadQuestionFixture, id int64) string {
	t.Helper()
	if v.byUser {
		_, err := f.c.AnswerLeadQuestion(t.Context(), id, v.input["text"])
		require.NoError(t, err)
		return ""
	}
	input := map[string]string{"id": fmt.Sprintf("q%d", id)}
	maps.Copy(input, v.input)
	resp := f.chiefTool(t, v.tool, input)
	require.False(t, resp.IsError, resp.Content)
	return resp.Content
}

var questionVerdicts = map[string]questionVerdict{
	"an answer":     {tool: QuestionAnswerToolName, input: map[string]string{"text": "Use main."}, wantAnswer: "Use main."},
	"a user answer": {input: map[string]string{"text": "Use dev."}, byUser: true, wantAnswer: "Use dev."},
	"a dismissal":   {tool: QuestionDismissToolName, input: map[string]string{"reason": "Not needed."}, wantDismissed: true},
}

func TestAStoppedLeadsResumeSaysWhetherItDismisses(t *testing.T) {
	t.Parallel()
	for name, tc := range questionVerdicts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			id := f.ask(t, "Which branch?")

			tc.send(t, f, id)
			f.eventuallyIdle(t)

			got := f.questionInjections(t, id)
			require.Len(t, got, 1)
			require.Equal(t, message.InjectionKindResume, got[0].Kind)
			require.Equal(t, tc.wantDismissed, got[0].Dismissed)
			require.Equal(t, tc.byUser, got[0].ByUser)
			require.Equal(t, tc.wantAnswer, got[0].Answer)
		})
	}
}

func TestARunningLeadsFollowUpSaysWhetherItDismisses(t *testing.T) {
	t.Parallel()
	for name, tc := range questionVerdicts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			id := f.ask(t, "Which branch?")
			started, release := f.leadModel.hold()
			defer release()
			task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
			require.NoError(t, err)
			resp := runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "keep going", Resume: f.handle, Description: "Fix the leak"})
			require.False(t, resp.IsError, resp.Content)
			<-started

			if content := tc.send(t, f, id); !tc.byUser {
				require.Contains(t, content, "still running, so your message was queued")
			}
			release()
			f.eventuallyIdle(t)

			got := f.questionInjections(t, id)
			require.Len(t, got, 1)
			require.Equal(t, message.InjectionKindFollowUp, got[0].Kind)
			require.Equal(t, tc.wantDismissed, got[0].Dismissed)
			require.Equal(t, tc.byUser, got[0].ByUser)
			require.Equal(t, tc.wantAnswer, got[0].Answer)
		})
	}
}
