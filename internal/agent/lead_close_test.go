package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func (f *leadQuestionFixture) lead(t *testing.T) session.Lead {
	t.Helper()
	lead, ok, err := f.env.sessions.GetLead(t.Context(), f.leadID)
	require.NoError(t, err)
	require.True(t, ok)
	return lead
}

// closedBy is who closed the fixture's lead, by the chief's lead list.
func (f *leadQuestionFixture) closedBy(t *testing.T) session.LeadCloser {
	t.Helper()
	leads, err := f.env.sessions.ChiefLeads(t.Context(), f.chief.ID, true)
	require.NoError(t, err)
	for _, l := range leads {
		if l.SessionID == f.leadID {
			return l.ClosedBy
		}
	}
	t.Fatalf("no lead %s", f.leadID)
	return ""
}

func (f *leadQuestionFixture) closeLead(t *testing.T) string {
	t.Helper()
	got := f.leadTool(t, LeadCloseToolName, map[string]string{"handle": f.handle})
	require.Contains(t, got, "Closing lead "+f.handle)
	return got
}

func TestLeadCloseClosesAStoppedLead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	f.closeLead(t)

	notice := queuedResult(t, f.store, f.chief.ID)
	require.Contains(t, notice.Text, fmt.Sprintf("Lead %s is closed.", f.handle))
	require.NotZero(t, f.lead(t).ClosedAt)
	require.Equal(t, session.LeadClosedByChief, f.closedBy(t))
	require.Contains(t, f.leadModel.lastPrompt(), config.DefaultChiefClosePrompt)
	call, err := f.env.sessions.GetSubagentCall(t.Context(), notice.CallID)
	require.NoError(t, err)
	require.True(t, call.Background)
	require.Equal(t, notice.Text, call.Result)
	require.Equal(t, "No open leads.", f.leadTool(t, LeadListToolName, map[string]any{}))
}

func TestLeadCloseDropsFollowUpsTheLeadNeverRead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.c.keepUnread(f.leadID, []string{"also do X"})

	f.closeLead(t)

	queuedResult(t, f.store, f.chief.ID)
	require.NotContains(t, f.leadModel.lastPrompt(), "also do X")
	require.Empty(t, f.c.takeUnread(f.leadID), "the close took them")
}

func TestLeadCloseUsesTheConfiguredPrompt(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.c.cfg.Config().Options.Chief = &config.ChiefOptions{ClosePrompt: "Follow hub/wrap.md."}

	f.closeLead(t)

	queuedResult(t, f.store, f.chief.ID)
	require.Contains(t, f.leadModel.lastPrompt(), "Follow hub/wrap.md.")
}

func TestLeadCloseOutlivesTheChiefsTurn(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	started, release := f.leadModel.hold()
	ctx, cancel := context.WithCancel(t.Context())
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, f.chief.ID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-esc")

	resp, err := f.chiefLeadTool(t, LeadCloseToolName).Run(ctx, fantasy.ToolCall{ID: "call-esc", Name: LeadCloseToolName, Input: fmt.Sprintf(`{"handle":%q}`, f.handle)})
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)
	<-started
	cancel()
	release()

	require.Contains(t, queuedResult(t, f.store, f.chief.ID).Text, "is closed.")
	require.NotZero(t, f.lead(t).ClosedAt)
}

func TestLeadCloseRefuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		setup func(t *testing.T, f *leadQuestionFixture) (want string, done func())
	}{
		"an unknown lead": {setup: func(t *testing.T, f *leadQuestionFixture) (string, func()) {
			return `You have no lead "nobody"`, func() {}
		}},
		"a running lead": {setup: func(t *testing.T, f *leadQuestionFixture) (string, func()) {
			started, release := f.leadModel.hold()
			task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
			require.NoError(t, err)
			resp := runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "keep going", Resume: f.handle, Description: "Fix the leak"})
			require.False(t, resp.IsError, resp.Content)
			<-started
			return fmt.Sprintf("Lead %s is running", f.handle), func() { release(); f.eventuallyIdle(t) }
		}},
		"a lead with open questions": {setup: func(t *testing.T, f *leadQuestionFixture) (string, func()) {
			first, second := f.ask(t, "Which branch?"), f.ask(t, "Which PR?")
			require.NoError(t, f.questions.ProposeAnswer(t.Context(), second, "this one", ""))
			return fmt.Sprintf("Lead %s has questions waiting: q%d (open), q%d (proposed)", f.handle, first, second), func() {}
		}},
		"a closed lead": {setup: func(t *testing.T, f *leadQuestionFixture) (string, func()) {
			markLeadClosed(t, f.env, f.leadID, time.Now())
			return fmt.Sprintf("Lead %s is already closed", f.handle), func() {}
		}},
		"a lead another process runs": {setup: func(t *testing.T, f *leadQuestionFixture) (string, func()) {
			require.NoError(t, f.env.sessions.CreateSubagentCall(t.Context(), session.SubagentCall{
				ID: "msg-9$$call-9", SessionID: f.leadID, Kind: session.SubagentCallResume, Background: true,
				State: session.SubagentCallRunning, InstanceID: "other", Pid: os.Getppid(),
			}))
			return fmt.Sprintf("Subagent %s is running in the background in another Anvil process", f.handle), func() {}
		}},
		"a lead whose model is gone": {setup: func(t *testing.T, f *leadQuestionFixture) (string, func()) {
			_, err := f.env.conn.ExecContext(t.Context(), `UPDATE subagents SET model = 'gone' WHERE session_id = ?`, f.leadID)
			require.NoError(t, err)
			return fmt.Sprintf("subagent_id %q can't be resumed: its model", f.handle), func() {}
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			want, done := tt.setup(t, f)
			defer done()
			handle := f.handle
			if name == "an unknown lead" {
				handle = "nobody"
			}
			resp := runTool(t, f.chiefLeadTool(t, LeadCloseToolName), f.chief.ID, map[string]string{"handle": handle})
			require.True(t, resp.IsError, resp.Content)
			require.Contains(t, resp.Content, want)
			require.NotContains(t, resp.Content, "Closing lead")
		})
	}
}

func TestLeadCloseFailsWhenTheLeadCantBeLookedUp(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.c.sessions = unreadableLeads{f.env.sessions}
	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, f.chief.ID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-close")

	_, err := f.chiefLeadTool(t, LeadCloseToolName).Run(ctx, fantasy.ToolCall{
		ID: "call-close", Name: LeadCloseToolName, Input: fmt.Sprintf(`{"handle":%q}`, f.handle),
	})

	require.ErrorContains(t, err, "database is locked")
	require.Zero(t, f.c.background.count(), "nothing was resumed")
}

func TestCloseOutcome(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		state    session.SubagentCallState
		closed   bool
		blocking []int64
		want     string
	}{
		"closed":      {state: session.SubagentCallCompleted, closed: true, want: "Lead h is closed."},
		"questions":   {state: session.SubagentCallCompleted, blocking: []int64{3, 4}, want: "Lead h stays open: questions q3, q4 came up during the close or are still open. Close it again once they're settled."},
		"failed":      {state: session.SubagentCallFailed, want: "Lead h stays open: the close failed."},
		"interrupted": {state: session.SubagentCallInterrupted, want: "Lead h stays open: the close was interrupted."},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, closeOutcome("h", tt.state, tt.closed, tt.blocking))
		})
	}
}

func TestACloseRacingALeadThatStartedIsRefused(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	// The lead starts after closableLead's checks and before the resume.
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "other-call", func(error) {})
	require.NoError(t, err)
	defer f.c.leases.release(lease)
	ctx := context.WithValue(t.Context(), tools.SessionIDContextKey, f.chief.ID)
	ctx = context.WithValue(ctx, tools.MessageIDContextKey, "msg-close")

	resp, err := f.c.resumeSubagent(ctx, config.AgentOrchestrator, chiefDepth, TaskParams{
		Prompt: config.DefaultChiefClosePrompt, Resume: f.handle, Description: "Fix the leak", RunInBackground: true,
	}, resumeOptions{closeLead: true}, fantasy.ToolCall{ID: "call-close"})

	require.ErrorIs(t, err, ErrLeadRunning, "a client's close gets the refusal typed")
	resp, err = refusedAsText(resp, err)
	require.NoError(t, err)
	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, fmt.Sprintf("Lead %s is running; retry once its result arrives.", f.handle))
	require.Empty(t, lease.finalise(), "the close prompt isn't queued as a follow-up")
	require.Zero(t, f.lead(t).ClosedAt)
}

func TestAnInterruptedCloseLeavesTheLeadOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	started, release := f.leadModel.hold()
	defer release()

	f.closeLead(t)
	<-started
	f.c.InterruptBackgroundTasks(t.Context())

	notice := queuedResult(t, f.store, f.chief.ID)
	require.Contains(t, notice.Text, fmt.Sprintf("Lead %s stays open: the close was interrupted.", f.handle))
	require.Zero(t, f.lead(t).ClosedAt)
}

func TestAQuestionAskedDuringTheCloseLeavesTheLeadOpen(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	started, release := f.leadModel.hold()
	defer release()

	f.closeLead(t)
	<-started
	id := f.ask(t, "Commit to main?")
	release()

	var notice string
	var wake jobevents.Wake
	require.Eventually(t, func() bool {
		results, _, _ := f.store.ClaimNotices(f.chief.ID, 5, nil)
		for _, r := range results {
			if r.CallID != questionNoticeID(id) {
				notice, wake = r.Text, r.Wake
			}
		}
		return notice != ""
	}, 5*time.Second, time.Millisecond)
	require.Contains(t, notice, fmt.Sprintf("Lead %s stays open: questions q%d came up during the close", f.handle, id))
	require.Equal(t, jobevents.WakeFree, wake, "a close that left the lead open wakes the chief")
	require.Zero(t, f.lead(t).ClosedAt)
}

func TestAClosedLeadCantBeResumed(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?")
	markLeadClosed(t, f.env, f.leadID, time.Now())
	want := fmt.Sprintf("Lead %s is closed and can't be resumed", f.handle)

	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	resp := runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "one more thing", Resume: f.handle, Description: "Fix the leak"})
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, want)

	resp = f.chiefTool(t, QuestionAnswerToolName, map[string]string{"id": fmt.Sprintf("q%d", id), "text": "Use main."})
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, want)
	require.Zero(t, f.question(t, id).AnswerSentAt, "the answer went back")
	require.Empty(t, updateTexts(t, f.store, f.chief.ID), "the refusal already told the chief")
}

// closedAfterLookup closes the lead once a resume has looked it up, as a
// close that ends while the resume waits for its lease would.
type closedAfterLookup struct {
	session.Service
	close   func()
	once    sync.Once
	checked chan struct{}
}

func (s *closedAfterLookup) GetSubagentByHandle(ctx context.Context, parentID, handle string) (session.Subagent, error) {
	sub, err := s.Service.GetSubagentByHandle(ctx, parentID, handle)
	s.once.Do(func() {
		s.close()
		close(s.checked)
	})
	return sub, err
}

func TestAResumeWaitingBehindACloseDoesntStartTheClosedLead(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "close-call", func(error) {})
	require.NoError(t, err)
	lease.finalise()
	sessions := &closedAfterLookup{
		Service: f.env.sessions, checked: make(chan struct{}),
		close: func() { markLeadClosed(t, f.env, f.leadID, time.Now()) },
	}
	f.c.sessions = sessions
	task, err := f.c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	done := make(chan fantasy.ToolResponse, 1)
	go func() {
		done <- runTaskTool(t, task, f.chief.ID, TaskParams{Prompt: "one more thing", Resume: f.handle, Description: "Fix the leak"})
	}()

	<-sessions.checked
	f.c.leases.release(lease)
	resp := <-done

	require.True(t, resp.IsError, resp.Content)
	require.Contains(t, resp.Content, fmt.Sprintf("Lead %s is closed and can't be resumed", f.handle))
	f.eventuallyIdle(t)
	require.NotContains(t, f.leadModel.allPrompts(), "one more thing")
}

// flakyCloseEnds fails the first fails close-call end writes.
type flakyCloseEnds struct {
	session.Service
	mu    sync.Mutex
	fails int
}

func (f *flakyCloseEnds) EndLeadCloseCall(ctx context.Context, id, instanceID string, state session.SubagentCallState, lastQuestion int64, notice func(bool, []int64) string, now time.Time) (bool, error) {
	f.mu.Lock()
	fail := f.fails > 0
	f.fails--
	f.mu.Unlock()
	if fail {
		return false, errors.New("database is locked")
	}
	return f.Service.EndLeadCloseCall(ctx, id, instanceID, state, lastQuestion, notice, now)
}

func TestACloseWhoseEndWriteKeepsFailingClosesTheLeadOnAdoption(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.c.sessions = &flakyCloseEnds{Service: f.env.sessions, fails: endRowAttempts}

	f.closeLead(t)
	f.eventuallyIdle(t)
	require.Zero(t, f.lead(t).ClosedAt, "the end write never landed")

	f.c.AdoptBackgroundCalls(t.Context())

	notice := queuedResult(t, f.store, f.chief.ID)
	require.Contains(t, notice.Text, fmt.Sprintf("Lead %s is closed.", f.handle))
	require.NotZero(t, f.lead(t).ClosedAt)
}

func TestALeadCloseARestartStoppedClosesTheLeadOnceItsResumeCompletes(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		close func(t *testing.T, f *leadQuestionFixture)
		want  session.LeadCloser
	}{
		"the chief's": {close: func(t *testing.T, f *leadQuestionFixture) { f.closeLead(t) }, want: session.LeadClosedByChief},
		"the user's": {close: func(t *testing.T, f *leadQuestionFixture) {
			_, err := f.c.CloseLead(t.Context(), f.leadID)
			require.NoError(t, err)
		}, want: session.LeadClosedByUser},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := closeAcrossARestart(t, tt.close)
			require.Equal(t, tt.want, f.closedBy(t), "the restarted call keeps its ID")
		})
	}
}

// closeAcrossARestart closes a lead with closeIt, restarts while the close
// runs, and checks the resumed close closes the lead.
func closeAcrossARestart(t *testing.T, closeIt func(t *testing.T, f *leadQuestionFixture)) *leadQuestionFixture {
	t.Helper()
	f := newLeadQuestionFixture(t)
	store := restart.NewStore(db.New(f.env.conn))
	WithRestarts(store, jobstore.Runner{InstanceID: testInstanceID, PID: os.Getpid(), StartToken: jobstore.SelfStartToken})(f.c)
	m := Model{
		Model:      f.leadModel,
		CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000},
		ModelCfg:   config.SelectedModel{Provider: reloadTestProvider, Model: reloadTestModel},
	}
	f.c.agents.Set(config.AgentLead+"|3", NewSessionAgent(SessionAgentOptions{
		LargeModel: m, SmallModel: m, SystemPrompt: "lead", IsYolo: true, IsSubAgent: true,
		Sessions: f.env.sessions, Messages: f.env.messages, OnQuestionsChanged: f.c.publishQuestions,
		OnQuestionsRead: f.c.questionsRead, restarts: f.c.restarts, admission: f.c.admission,
	}))
	settled := f.ask(t, "Which branch?")
	require.Contains(t, queuedResult(t, f.store, f.chief.ID).Text, "Which branch?")
	_, err := f.env.conn.ExecContext(t.Context(), `UPDATE lead_questions SET state = 'answered' WHERE id = ?`, settled)
	require.NoError(t, err)
	started, release := f.leadModel.hold()
	closeIt(t, f)
	<-started

	require.NoError(t, f.c.Drain(t.Context(), time.Millisecond, DrainOptions{}))
	markers, err := store.Markers(t.Context(), testInstanceID)
	require.NoError(t, err)
	require.Len(t, markers, 1)
	release()
	require.NoError(t, f.c.ResumeAfterRestart(t.Context()))

	require.Contains(t, queuedResult(t, f.store, f.chief.ID).Text, fmt.Sprintf("Lead %s is closed.", f.handle))
	require.NotZero(t, f.lead(t).ClosedAt)
	return f
}

func TestALeadCloseThatRecordedNothingEndsSilently(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	f.closeLead(t)

	notice := queuedResult(t, f.store, f.chief.ID)
	require.Contains(t, notice.Text, fmt.Sprintf("Lead %s is closed.", f.handle))
	require.Equal(t, jobevents.WakeNever, notice.Wake, "the notice waits for the chief's next turn")
	require.NotZero(t, f.lead(t).ClosedAt)
}

func TestWhetherALeadCloseWakesTheChiefDependsOnWhatItRecorded(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		tool, input string
		want        jobevents.Wake
	}{
		"a git commit":        {tool: tools.BashToolName, input: `{"command":"git -C ../tooling commit -m notes"}`, want: jobevents.WakeFree},
		"an edit":             {tool: tools.EditToolName, input: `{"file_path":"notes.md"}`, want: jobevents.WakeFree},
		"a multiedit":         {tool: tools.MultiEditToolName, input: `{}`, want: jobevents.WakeFree},
		"a write":             {tool: tools.WriteToolName, input: `{}`, want: jobevents.WakeFree},
		"a delegation":        {tool: TaskToolName, input: `{}`, want: jobevents.WakeFree},
		"unreadable bash":     {tool: tools.BashToolName, input: `{`, want: jobevents.WakeFree},
		"a read-only command": {tool: tools.BashToolName, input: `{"command":"git status"}`, want: jobevents.WakeNever},
		"a read":              {tool: tools.ViewToolName, input: `{"file_path":"notes.md"}`, want: jobevents.WakeNever},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			started, release := f.leadModel.hold()
			defer release()

			f.closeLead(t)
			<-started
			f.addCall(t, tc.tool, tc.input)
			release()

			notice := queuedResult(t, f.store, f.chief.ID)
			require.Contains(t, notice.Text, "is closed.")
			require.Equal(t, tc.want, notice.Wake)
		})
	}
}

func TestALeadCloseWakesTheChiefWhenItsTurnCantBeFound(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	started, release := f.leadModel.hold()
	defer release()

	f.closeLead(t)
	<-started
	f.c.cfg.Config().Options.Chief = &config.ChiefOptions{ClosePrompt: "A prompt the close didn't get."}
	release()

	require.Equal(t, jobevents.WakeFree, queuedResult(t, f.store, f.chief.ID).Wake, "unsure, so the chief hears of it")
}

// addCall stores an assistant message calling tool with input in the
// lead's session.
func (f *leadQuestionFixture) addCall(t *testing.T, tool, input string) {
	t.Helper()
	_, err := f.env.messages.Create(t.Context(), f.leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "tc-" + tool, Name: tool, Input: input, Finished: true}},
	})
	require.NoError(t, err)
}
