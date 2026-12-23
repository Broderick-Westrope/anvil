package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
	"github.com/stretchr/testify/require"
)

// askedSeen is what a lead started at a tool call would be asked: the
// run's own asked, or the lead it would inherit from.
type askedSeen struct {
	asked *session.LeadAsked
	from  string
}

// askedProbe returns a tool that records, at each call, what a lead it
// started would be asked.
func askedProbe(onCall func(call int)) (fantasy.AgentTool, func() []askedSeen) {
	var mu sync.Mutex
	var seen []askedSeen
	tool := stepTool("probe", func(ctx context.Context, call int) fantasy.ToolResponse {
		asked, from := askedRunOf(ctx).forLead()
		mu.Lock()
		seen = append(seen, askedSeen{asked: asked, from: from})
		mu.Unlock()
		if onCall != nil {
			onCall(call)
		}
		return fantasy.NewTextResponse("ok")
	})
	return tool, func() []askedSeen {
		mu.Lock()
		defer mu.Unlock()
		return append([]askedSeen(nil), seen...)
	}
}

// leadReport queues a finished background call's report from a new child
// of parentID, as a lead's would arrive, and returns the child's session.
func leadReport(t *testing.T, env fakeEnv, store *jobevents.Store, parentID, callID string) string {
	t.Helper()
	return reportNotice(t, env, store, parentID, callID, jobevents.ChildResult{Wake: jobevents.WakeFree, Unsteered: true})
}

// reportNotice is leadReport with the notice's wake and aside as in r,
// and no source when r's is "-".
func reportNotice(t *testing.T, env fakeEnv, store *jobevents.Store, parentID, callID string, r jobevents.ChildResult) string {
	t.Helper()
	finishedBackgroundCall(t, env, parentID, callID, "- Subagent done")
	call, err := env.sessions.GetSubagentCall(t.Context(), callID)
	require.NoError(t, err)
	r.CallID, r.SessionID, r.Text = callID, parentID, "- Subagent done"
	if r.Source != "-" {
		r.Source = call.SessionID
	} else {
		r.Source = ""
	}
	store.AddChildResult(r)
	return call.SessionID
}

func userMessageID(t *testing.T, env fakeEnv, sessionID string) string {
	t.Helper()
	msgs, err := env.messages.List(t.Context(), sessionID)
	require.NoError(t, err)
	for _, m := range msgs {
		if m.Role == message.User {
			return m.ID
		}
	}
	t.Fatal("no user message")
	return ""
}

func TestAPromptRunsLeadsAreAskedThePrompt(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", askedMaxChars+20)
	tests := map[string]struct {
		prompt      string
		attachments []message.Attachment
		want        string
	}{
		"as typed":                    {prompt: "Ship tally's CSV export\nand its docs", want: "Ship tally's CSV export\nand its docs"},
		"cut to its first characters": {prompt: long, want: strings.Repeat("é", askedMaxChars)},
		"attachments named": {
			prompt:      "Match this",
			attachments: []message.Attachment{{FileName: "mock.png", MimeType: "image/png", Content: []byte("x")}, {FileName: "notes.md", MimeType: "text/markdown", Content: []byte("y")}},
			want:        "Match this\nAttached: mock.png, notes.md",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
			require.NoError(t, err)
			store, _ := newJobEventsStore()
			probe, seen := askedProbe(nil)
			a := jobEventsAgent(env, env.messages, &dispatchModel{toolName: "probe"}, store, probe)
			before := time.Now().UnixMilli()

			_, err = a.Run(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, Prompt: tc.prompt, Attachments: tc.attachments, NonInteractive: true, asked: &askedRun{}})

			require.NoError(t, err)
			got := seen()
			require.Len(t, got, 1)
			require.Empty(t, got[0].from)
			require.NotNil(t, got[0].asked)
			require.Equal(t, session.LeadAskedPrompt, got[0].asked.Kind)
			require.Equal(t, tc.want, got[0].asked.Text)
			require.Empty(t, got[0].asked.Question)
			require.Equal(t, userMessageID(t, env, sess.ID), got[0].asked.ChiefMessageID)
			require.GreaterOrEqual(t, got[0].asked.At, before)
			require.LessOrEqual(t, got[0].asked.At, time.Now().UnixMilli())
		})
	}
}

func TestARunTheUserDidntSubmitTracksNoAsked(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Lead", t.TempDir())
	require.NoError(t, err)
	probe, seen := askedProbe(nil)
	a := jobEventsAgent(env, env.messages, &dispatchModel{toolName: "probe"}, nil, probe)

	_, err = a.Run(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, Prompt: "Ship tally", NonInteractive: true})

	require.NoError(t, err)
	require.Equal(t, []askedSeen{{}}, seen(), "a lead's or specialist's prompt isn't the user's")
}

func TestAnAnswerRunsLeadsAreAskedTheAnswer(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	probe, seen := askedProbe(nil)
	a := jobEventsAgent(env, env.messages, &dispatchModel{toolName: "probe"}, store, probe)
	answer := &askAnswer{ask: session.LeadQuestion{Body: "Point ferry at v0.1.1?\n\nThe tag is cut."}, text: strings.Repeat("y", askedMaxChars+1)}

	_, err = a.Run(dispatchCtx(t), SessionAgentCall{
		SessionID: sess.ID, Prompt: "About @chief (answer to ask q3): Point ferry at v0.1.1?\n\nYes", NonInteractive: true,
		asked: &askedRun{answer: answer},
	})

	require.NoError(t, err)
	got := seen()
	require.Len(t, got, 1)
	require.Equal(t, &session.LeadAsked{
		Kind: session.LeadAskedAnswer, Question: "Point ferry at v0.1.1?", Text: strings.Repeat("y", askedMaxChars),
		At: got[0].asked.At, ChiefMessageID: userMessageID(t, env, sess.ID),
	}, got[0].asked)
}

func TestAnAnswersQuestionIsCutToItsFirstLinesStart(t *testing.T) {
	t.Parallel()
	question := strings.Repeat("Point ferry at v0.1.1? ", 30)
	r := &askedRun{answer: &askAnswer{ask: session.LeadQuestion{Body: question + "\n\nThe tag is cut."}, text: "Yes"}}

	r.beginPrompt("Yes", nil, "m1", time.UnixMilli(5000))

	asked, _ := r.forLead()
	require.NotNil(t, asked)
	require.Equal(t, question[:200]+"...", asked.Question)
}

func TestARunThatHeardAReportBeforeStartingALeadAsksNothing(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	probe, seen := askedProbe(func(call int) {
		if call == 0 {
			leadReport(t, env, store, sess.ID, "msg-1$$call-1")
		}
	})
	a := jobEventsAgent(env, env.messages, &dispatchModel{toolName: "probe"}, store, probe)

	_, err = a.Run(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, Prompt: "Ship it", NonInteractive: true, asked: &askedRun{}})

	require.NoError(t, err)
	got := seen()
	require.Len(t, got, 2)
	require.NotNil(t, got[0].asked, "before the report, the prompt")
	require.Equal(t, askedSeen{}, got[1], "the lead may follow the report, not the prompt")
}

func TestARunKeepsItsPromptOnlyThroughAClosedLeadsNotice(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		notice jobevents.ChildResult
		keeps  bool
	}{
		"a closed lead's notice":                      {notice: jobevents.ChildResult{Wake: jobevents.WakeNever, Aside: true}, keeps: true},
		"a waiting lead's or cancelled call's notice": {notice: jobevents.ChildResult{Wake: jobevents.WakeNever}},
		"a recovered notice with no source":           {notice: jobevents.ChildResult{Wake: jobevents.WakeNever, Source: "-"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
			require.NoError(t, err)
			store, _ := newJobEventsStore()
			probe, seen := askedProbe(func(call int) {
				if call == 0 {
					reportNotice(t, env, store, sess.ID, "msg-1$$call-1", tc.notice)
				}
			})
			a := jobEventsAgent(env, env.messages, &dispatchModel{toolName: "probe"}, store, probe)

			_, err = a.Run(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, Prompt: "Ship it", NonInteractive: true, asked: &askedRun{}})

			require.NoError(t, err)
			got := seen()
			require.Len(t, got, 2)
			require.NotNil(t, got[0].asked, "before the notice, the prompt")
			if !tc.keeps {
				require.Equal(t, askedSeen{}, got[1], "the chief may act on the notice rather than its prompt")
				return
			}
			require.NotNil(t, got[1].asked, "a closed lead's work is finished")
			require.Equal(t, "Ship it", got[1].asked.Text)
		})
	}
}

func TestARunWhoseBackstopCarriedAReportAsksNothing(t *testing.T) {
	t.Parallel()
	f := newNoticeFixture(t)
	afterB, _ := f.deliveredOnLaterBranch(t)
	f.moveTo(t, afterB)
	asked := &askedRun{}

	f.runWith(t, SessionAgentCall{Prompt: "Ship it", state: &runState{carryMissed: true}, asked: asked}, f.env.messages, &scriptedModel{})

	got, from := asked.forLead()
	require.Nil(t, got, "the carried report came from a lead the run can't name")
	require.Empty(t, from)
}

func TestAWakeInheritsOnlyFromTheOneLeadThatReported(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		reports int
		job     bool
		steered bool
		inherit bool
	}{
		"one lead's report":                  {reports: 1, inherit: true},
		"one lead's steered report":          {reports: 1, steered: true},
		"two leads' reports":                 {reports: 2},
		"a job's notice alone":               {job: true},
		"a lead's report and a job's notice": {reports: 1, job: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
			require.NoError(t, err)
			store, owners := newJobEventsStore()
			var sources []string
			for i := range tc.reports {
				r := jobevents.ChildResult{Wake: jobevents.WakeFree, Unsteered: !tc.steered}
				sources = append(sources, reportNotice(t, env, store, sess.ID, fmt.Sprintf("msg-%d$$call-%d", i, i), r))
			}
			if tc.job {
				owners.set("J01", sess.ID)
				store.JobCompleted(completedJob("J01", sess.ID), "")
			}
			probe, seen := askedProbe(nil)
			a := jobEventsAgent(env, env.messages, &dispatchModel{toolName: "probe"}, store, probe)

			_, err = a.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: sess.ID, NonInteractive: true}, allowWake)

			require.NoError(t, err)
			got := seen()
			require.Len(t, got, 1)
			want := askedSeen{}
			if tc.inherit {
				want.from = sources[0]
			}
			require.Equal(t, want, got[0])
		})
	}
}

func TestAskedRunRules(t *testing.T) {
	t.Parallel()
	report := func(source string) jobevents.ChildResult {
		return jobevents.ChildResult{Kind: jobevents.ResultChild, Source: source, Wake: jobevents.WakeFree, Unsteered: true}
	}
	// steered is a report whose call took the user's input.
	steered := func(source string) jobevents.ChildResult {
		return jobevents.ChildResult{Kind: jobevents.ResultChild, Source: source, Wake: jobevents.WakeFree}
	}
	// quiet is a call's notice that doesn't wake and isn't aside: a
	// waiting lead's, or a cancelled or interrupted call's.
	quiet := func(source string) jobevents.ChildResult {
		return jobevents.ChildResult{Kind: jobevents.ResultChild, Source: source, Wake: jobevents.WakeNever, Unsteered: true}
	}
	closed := func(source string) jobevents.ChildResult {
		return jobevents.ChildResult{Kind: jobevents.ResultChild, Source: source, Wake: jobevents.WakeNever, Aside: true}
	}
	question := jobevents.ChildResult{Kind: jobevents.ResultQuestion, Source: "lead-a"}
	answered := jobevents.ChildResult{Kind: jobevents.ResultUpdate, Source: "lead-b", Wake: jobevents.WakeNever, Text: "- You answered @lead-b's q4"}
	messaged := jobevents.ChildResult{Kind: jobevents.ResultUpdate, Source: "lead-b", Wake: jobevents.WakeNever, Text: "- You messaged @lead-b: also the docs"}
	watch := jobevents.ChildResult{Kind: jobevents.ResultUpdate, Source: "tally-ci", Wake: jobevents.WakeFree}
	at := time.UnixMilli(5000)
	tests := map[string]struct {
		run      func(r *askedRun)
		prompted bool
		from     string
	}{
		"a prompt": {run: func(r *askedRun) { r.beginPrompt("go", nil, "m1", at) }, prompted: true},
		"a prompt then a You answered update": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{answered}, false)
		}},
		"a prompt then a You messaged update": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{messaged}, false)
		}},
		"a prompt then a waking watch update": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{watch}, false)
		}},
		"a prompt then a job's notice": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered(nil, true)
		}},
		"a wake by a watch and one report": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{watch, report("lead-a")}, false)
		}},
		"a prompt then a question": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{question}, false)
		}},
		"a prompt then a report": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
		}},
		"a second begin is ignored": {run: func(r *askedRun) {
			r.beginWake()
			r.beginPrompt("continue", nil, "m2", at)
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
		}, from: "lead-a"},
		"a wake by one lead's reports": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a"), report("lead-a")}, false)
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
		}, from: "lead-a"},
		"a wake by one lead's report that hears an update": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
			r.delivered([]jobevents.ChildResult{answered}, false)
		}},
		"a wake whose notice named no lead, then a report": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered(nil, false)
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
		}},
		"a wake by a question": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{question}, false)
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
		}},
		"a wake by a report and a question": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a"), question}, false)
		}},
		"a wake that hears a second lead": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
			r.delivered([]jobevents.ChildResult{report("lead-b")}, false)
		}},
		"a wake by a job's notice": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered(nil, true)
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
		}},
		"a prompt then a closed lead's notice": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{closed("lead-a")}, false)
		}, prompted: true},
		"a prompt then a waiting or cancelled call's notice": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{quiet("lead-a")}, false)
		}},
		"a wake by a job and a closed lead's notice": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{closed("lead-a")}, true)
		}},
		"a wake by a report beside a closed lead's notice": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{closed("lead-b"), report("lead-a")}, false)
		}, from: "lead-a"},
		"a wake by a closed lead's notice alone, then a report": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{closed("lead-b")}, false)
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
		}},
		"a wake by a report and a job": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a")}, true)
		}},
		"a wake by a report beside a waiting lead's notice": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{quiet("lead-b"), report("lead-a")}, false)
		}},
		"a wake whose first notice is only a waiting lead's": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{quiet("lead-a")}, false)
		}},
		"a wake by a job beside a waiting lead's notice": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{quiet("lead-a")}, true)
		}},
		"a wake by a report beside the same lead's quiet notice": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{quiet("lead-a"), report("lead-a")}, false)
		}, from: "lead-a"},
		"a wake by a report then the same lead's quiet notice": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
			r.delivered([]jobevents.ChildResult{quiet("lead-a")}, false)
		}, from: "lead-a"},
		"a wake by a report that hears a job later": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
			r.delivered(nil, true)
		}},
		"a prompt then a carried notice, even a job's alone": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.carried()
		}},
		"a wake by one lead's report, then a carried report": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
			r.carried()
		}},
		"a prompt then a notice with no source": {run: func(r *askedRun) {
			r.beginPrompt("go", nil, "m1", at)
			r.delivered([]jobevents.ChildResult{quiet("")}, false)
		}},
		"a wake by a report beside a notice with no source": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a"), quiet("")}, false)
		}},
		"a wake by a steered report": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{steered("lead-a")}, false)
		}},
		"a wake by a report, then the same lead's steered report": {run: func(r *askedRun) {
			r.beginWake()
			r.delivered([]jobevents.ChildResult{report("lead-a")}, false)
			r.delivered([]jobevents.ChildResult{steered("lead-a")}, false)
		}},
		"a wake by a report beside a closed lead's steered notice": {run: func(r *askedRun) {
			r.beginWake()
			closedSteered := closed("lead-b")
			closedSteered.Unsteered = false
			r.delivered([]jobevents.ChildResult{closedSteered, report("lead-a")}, false)
		}, from: "lead-a"},
		"a wake by a question, however it's marked": {run: func(r *askedRun) {
			r.beginWake()
			q := question
			q.Wake = jobevents.WakeFree
			q.Unsteered = true
			r.delivered([]jobevents.ChildResult{q}, false)
		}},
		"nothing begun": {run: func(r *askedRun) { r.delivered([]jobevents.ChildResult{report("lead-a")}, false) }},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &askedRun{}
			tc.run(r)
			asked, from := r.forLead()
			require.Equal(t, tc.from, from)
			if !tc.prompted {
				require.Nil(t, asked)
				return
			}
			require.Equal(t, &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: "go", At: 5000, ChiefMessageID: "m1"}, asked)
		})
	}
	var none *askedRun
	none.beginPrompt("go", nil, "m1", at)
	none.beginWake()
	none.delivered([]jobevents.ChildResult{report("lead-a")}, false)
	none.carried()
	asked, from := none.forLead()
	require.Nil(t, asked, "a nil run asks nothing")
	require.Empty(t, from)
}

func TestForLeadReturnsACopy(t *testing.T) {
	t.Parallel()
	r := &askedRun{}
	r.beginPrompt("go", nil, "m1", time.UnixMilli(1))
	first, _ := r.forLead()
	first.Text = "changed"
	second, _ := r.forLead()
	require.Equal(t, "go", second.Text)
}

func TestAContinuationKeepsWhatStartedTheRun(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	store, _ := newJobEventsStore()
	probe, seen := askedProbe(nil)
	a := jobEventsAgent(env, env.messages, &dispatchModel{toolName: "probe"}, store, probe).(*sessionAgent)
	asked := &askedRun{}
	asked.beginPrompt("Ship tally's export", nil, "msg-first", time.UnixMilli(10))
	call := SessionAgentCall{SessionID: sess.ID, Prompt: "Ship tally's export", NonInteractive: true, asked: asked}

	_, err = a.continuation(continuationOf(call)).run(dispatchCtx(t))

	require.NoError(t, err)
	got := seen()
	require.Len(t, got, 1)
	require.Equal(t, &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: "Ship tally's export", At: 10, ChiefMessageID: "msg-first"}, got[0].asked,
		"the continuation's own prompt isn't what he asked")
}

func TestACallTookTheUsersInputOnlyWhenHisMessageOrAnswerReachedIt(t *testing.T) {
	t.Parallel()
	deliver := func(l *subagentLease) { l.recordDelivered(l.takePending()...) }
	tests := map[string]struct {
		params subAgentParams
		lease  func(l *subagentLease)
		want   bool
	}{
		"nothing":              {},
		"resumed by the chief": {params: subAgentParams{Resume: &session.Subagent{Handle: "tally-lint"}}},
		"the user's steer": {lease: func(l *subagentLease) {
			require.NoError(t, l.steer("use the v2 API", false, steerSender{}))
			deliver(l)
		}, want: true},
		"the user's interrupting steer": {lease: func(l *subagentLease) {
			require.NoError(t, l.steer("stop", true, steerSender{}))
			deliver(l)
		}, want: true},
		"a review the user sent": {lease: func(l *subagentLease) {
			require.NoError(t, l.steer("Review: rename it", false, steerSender{untyped: true}))
			deliver(l)
		}, want: true},
		"the user's answer as a follow-up": {lease: func(l *subagentLease) {
			require.NoError(t, l.followUpAnswer("The user answered your question q4:\n\nYes", questionDelivery{id: 4}, SteerFromUserAnswer))
			deliver(l)
		}, want: true},
		"the chief's answer as a follow-up": {lease: func(l *subagentLease) {
			require.NoError(t, l.followUpAnswer("The chief answered your question q4:\n\nYes", questionDelivery{id: 4}, SteerFromChief))
			deliver(l)
		}},
		"the chief's follow-up": {lease: func(l *subagentLease) {
			require.NoError(t, l.followUp("also the docs"))
			deliver(l)
		}},
		"the user's steer, never delivered": {lease: func(l *subagentLease) {
			require.NoError(t, l.steer("use the v2 API", false, steerSender{}))
		}},
		"resumed with the user's answer": {
			params: subAgentParams{resumeOptions: resumeOptions{question: questionDelivery{id: 4}, answeredByUser: true}}, want: true,
		},
		"resumed with the chief's answer":             {params: subAgentParams{resumeOptions: resumeOptions{question: questionDelivery{id: 4}}}},
		"continued after a restart, which can't tell": {params: subAgentParams{afterRestart: &restartedCall{}}, want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var leases subagentLeases
			lease, err := leases.acquire("lead-1", "", "msg$$call", func(error) {})
			require.NoError(t, err)
			if tc.lease != nil {
				tc.lease(lease)
			}
			call := &taskCall{lease: lease, params: tc.params}

			require.Equal(t, tc.want, call.tookUserInput())
		})
	}
}

func TestABackgroundCallsReportSaysWhetherItTookTheUsersInput(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		steer     func(l *subagentLease) error
		unsteered bool
	}{
		"no input":              {unsteered: true},
		"the chief's follow-up": {steer: func(l *subagentLease) error { return l.followUp("also the docs") }, unsteered: true},
		"the user's steer":      {steer: func(l *subagentLease) error { return l.steer("use the v2 API", false, steerSender{}) }},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _, parent, store := newBackgroundCoordinator(t)
			agent := newMockAgent(testProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
				if len(call.Injections) > 0 {
					call.state.acceptedUserID = "u2"
				} else if tc.steer != nil {
					require.NoError(t, tc.steer(call.steering))
				}
				return agentResultWithText("done"), nil
			})

			_, err := c.runSubAgent(t.Context(), backgroundParams(parent.ID, "call-1", agent))
			require.NoError(t, err)

			require.Equal(t, tc.unsteered, queuedResult(t, store, parent.ID).Unsteered)
		})
	}
}

func TestANewLeadStoresWhatItWasAsked(t *testing.T) {
	t.Parallel()
	prompt := &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: "Ship ferry", At: 7, ChiefMessageID: "msg-9"}
	woken := func(source string) *askedRun {
		r := &askedRun{}
		r.beginWake()
		r.delivered([]jobevents.ChildResult{{Kind: jobevents.ResultChild, Source: source, Wake: jobevents.WakeFree, Unsteered: true}}, false)
		return r
	}
	tests := map[string]struct {
		run  func(leads map[string]string) *askedRun
		want *session.LeadAsked
	}{
		"the run's prompt": {
			run: func(map[string]string) *askedRun {
				r := &askedRun{}
				r.beginPrompt("Ship ferry", nil, "msg-9", time.UnixMilli(7))
				return r
			},
			want: prompt,
		},
		"inherited from the lead that reported": {
			run:  func(leads map[string]string) *askedRun { return woken(leads["tidepool-sync"]) },
			want: &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: "Ship ferry", At: 7, ChiefMessageID: "msg-9", Via: "tidepool-sync"},
		},
		"inherited again, through the latest lead": {
			run:  func(leads map[string]string) *askedRun { return woken(leads["studio-site"]) },
			want: &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: "Ship ferry", At: 7, ChiefMessageID: "msg-9", Via: "studio-site"},
		},
		"inherited from a lead started by an answer": {
			run: func(leads map[string]string) *askedRun { return woken(leads["harbour-tags"]) },
			want: &session.LeadAsked{
				Kind: session.LeadAskedAnswer, Question: "Point ferry at v0.1.1?", Text: "Yes", At: 6, ChiefMessageID: "msg-8", Via: "harbour-tags",
			},
		},
		"the reporting lead asked nothing": {
			run: func(leads map[string]string) *askedRun { return woken(leads["bare-lead"]) },
		},
		"the reporter isn't a lead": {
			run: func(map[string]string) *askedRun { return woken("no-such-lead") },
		},
		"no run": {
			run: func(map[string]string) *askedRun { return nil },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, chief, store := newChiefBackgroundCoordinator(t)
			leads := map[string]string{
				"tidepool-sync": storeLead(t, c, chief.ID, "tidepool-sync", prompt),
				"studio-site": storeLead(t, c, chief.ID, "studio-site", &session.LeadAsked{
					Kind: session.LeadAskedPrompt, Text: "Ship ferry", At: 7, ChiefMessageID: "msg-9", Via: "tidepool-sync",
				}),
				"harbour-tags": storeLead(t, c, chief.ID, "harbour-tags", &session.LeadAsked{
					Kind: session.LeadAskedAnswer, Question: "Point ferry at v0.1.1?", Text: "Yes", At: 6, ChiefMessageID: "msg-8",
				}),
				"bare-lead": storeLead(t, c, chief.ID, "bare-lead", nil),
			}
			task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
			require.NoError(t, err)
			ctx := withAskedRun(t.Context(), tc.run(leads))

			resp := runTaskToolCtx(t, ctx, task, chief.ID, TaskParams{Prompt: "p", SubagentType: config.AgentLead, Description: "Fix the leak"})

			require.False(t, resp.IsError, resp.Content)
			queuedResult(t, store, chief.ID)
			handle := strings.TrimPrefix(subagentIDFooter.FindString(resp.Content), "\n\nsubagent_id: ")
			sub, err := c.sessions.GetSubagentByHandle(t.Context(), chief.ID, handle)
			require.NoError(t, err)
			lead, ok, err := c.sessions.GetLead(t.Context(), sub.SessionID)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, tc.want, lead.Asked)
		})
	}
}

func TestAResumedLeadKeepsWhatItWasFirstAsked(t *testing.T) {
	t.Parallel()
	c, chief, store := newChiefBackgroundCoordinator(t)
	task, err := c.taskTool(t.Context(), config.AgentOrchestrator, chiefDepth)
	require.NoError(t, err)
	first := &askedRun{}
	first.beginPrompt("Ship ferry", nil, "msg-1", time.UnixMilli(1))
	started := runTaskToolCtx(t, withAskedRun(t.Context(), first), task, chief.ID, TaskParams{Prompt: "p", SubagentType: config.AgentLead, Description: "Fix the leak"})
	require.False(t, started.IsError, started.Content)
	queuedResult(t, store, chief.ID)
	require.Eventually(t, func() bool { return c.background.count() == 0 }, 5*time.Second, time.Millisecond)
	handle := strings.TrimPrefix(subagentIDFooter.FindString(started.Content), "\n\nsubagent_id: ")

	later := &askedRun{}
	later.beginPrompt("Something else", nil, "msg-2", time.UnixMilli(2))
	resumed := runTaskToolCtx(t, withAskedRun(t.Context(), later), task, chief.ID, TaskParams{Prompt: "again", Resume: handle, Description: "Fix the leak"})
	require.False(t, resumed.IsError, resumed.Content)
	queuedResult(t, store, chief.ID)

	sub, err := c.sessions.GetSubagentByHandle(t.Context(), chief.ID, handle)
	require.NoError(t, err)
	lead, _, err := c.sessions.GetLead(t.Context(), sub.SessionID)
	require.NoError(t, err)
	require.Equal(t, "Ship ferry", lead.Asked.Text)
}

// storeLead stores a lead of chiefID with handle and asked, and returns
// its session.
func storeLead(t *testing.T, c *coordinator, chiefID, handle string, asked *session.LeadAsked) string {
	t.Helper()
	child, err := c.sessions.CreateTaskSession(t.Context(), "msg$$"+handle, chiefID, handle)
	require.NoError(t, err)
	_, err = c.sessions.CreateLeadSubagent(t.Context(), session.Subagent{
		SessionID: child.ID, ParentSessionID: chiefID, Handle: handle, Origin: session.SubagentOriginTask,
		AgentType: config.AgentLead, Depth: 3, Provider: reloadTestProvider, Model: reloadTestModel,
	}, session.Lead{ChiefSessionID: chiefID, Asked: asked}, session.SubagentCall{ID: child.ID + "-start", SessionID: child.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	return child.ID
}

func TestTheUsersAnswerCarriesTheAskIntoItsRun(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Point ferry at v0.1.1?\n\nThe tag is cut.", "")
	calls := make(chan SessionAgentCall, 1)
	orch := newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls <- call
		return agentResultWithText("ok"), nil
	})
	orch.model.ModelCfg.Model = reloadTestModel
	f.c.setOrchestratorForTest(orch)

	_, err := f.c.AnswerChiefAsk(t.Context(), id, "Yes")
	require.NoError(t, err)

	var call SessionAgentCall
	select {
	case call = <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("the answer never ran")
	}
	call.asked.beginPrompt(call.Prompt, nil, "msg-1", time.UnixMilli(3))
	asked, _ := call.asked.forLead()
	require.Equal(t, &session.LeadAsked{Kind: session.LeadAskedAnswer, Question: "Point ferry at v0.1.1?", Text: "Yes", At: 3, ChiefMessageID: "msg-1"}, asked)
}

func TestAnAnswerIsQueuedAsNotTypedSinceItsAskCantCrossTheWire(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.fileAsk(t, "Point ferry at v0.1.1?", "")
	f.c.admission.startDrain()

	_, err := f.c.AnswerChiefAsk(t.Context(), id, "Yes")
	require.NoError(t, err)

	items := f.c.QueuedItems(f.chief.ID)
	require.Len(t, items, 1)
	require.True(t, items[0].Input.Untyped, "its text is headed for the chief, not as typed")
	f.c.admission.endDrain()
}

// submittedRun submits prompt with input to a chief's coordinator and
// returns the call its run got.
func submittedRun(t *testing.T, prompt string, input QueuedInput) SessionAgentCall {
	t.Helper()
	c, chief, _ := newChiefBackgroundCoordinator(t)
	c.cfg.Overrides().ChiefSessionID = chief.ID
	calls := make(chan SessionAgentCall, 1)
	orch := newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls <- call
		return agentResultWithText("ok"), nil
	})
	orch.model.ModelCfg.Model = reloadTestModel
	c.setOrchestratorForTest(orch)

	_, err := c.SubmitInput(t.Context(), chief.ID, prompt, input)
	require.NoError(t, err)

	select {
	case call := <-calls:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("the prompt never ran")
		return SessionAgentCall{}
	}
}

func TestAPromptRunsLeadsAreAskedWhatWasTyped(t *testing.T) {
	t.Parallel()
	skill := skills.FormatContentXML("tally-release", "Cut a release of tally.")
	expansion := commands.FormatExpansionXML("/review ferry", "", "Review ferry's open PR carefully.")
	tests := map[string]struct {
		prompt string
		input  QueuedInput
		want   string
	}{
		"skill chips":         {prompt: skill + "\n\nShip it", input: QueuedInput{Text: "Ship it", Skills: []string{"tally-release"}}, want: "Ship it"},
		"a command expansion": {prompt: expansion, input: QueuedInput{Text: "/review ferry"}, want: "/review ferry"},
		"a command with skills": {
			prompt: skill + "\n\n" + expansion, input: QueuedInput{Text: "/review ferry", Skills: []string{"tally-release"}}, want: "/review ferry",
		},
		"no input, as the GUI sends a prompt alone": {prompt: "Ship tally", want: "Ship tally"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			call := submittedRun(t, tc.prompt, tc.input)

			call.asked.beginPrompt(call.Prompt, nil, "msg-1", time.UnixMilli(3))

			asked, _ := call.asked.forLead()
			require.Equal(t, &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: tc.want, At: 3, ChiefMessageID: "msg-1"}, asked)
		})
	}
}

func TestAPromptWithOnlySkillsAndAttachmentsTypedAsksNothing(t *testing.T) {
	t.Parallel()
	skill := skills.FormatContentXML("tally-release", "Cut a release of tally.")
	notes := []message.Attachment{{FileName: "notes.md", MimeType: "text/markdown", Content: []byte("Ship the CSV export")}}
	tests := map[string]struct {
		prompt string
		input  QueuedInput
	}{
		"a skill chip":                   {prompt: skill + "\n\n", input: QueuedInput{Skills: []string{"tally-release"}}},
		"a text attachment":              {prompt: "Ship the CSV export", input: QueuedInput{Attachments: notes}},
		"a skill chip and an attachment": {prompt: skill + "\n\n", input: QueuedInput{Attachments: notes, Skills: []string{"tally-release"}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			call := submittedRun(t, tc.prompt, tc.input)

			call.asked.beginPrompt(call.Prompt, call.Attachments, "msg-1", time.UnixMilli(3))

			asked, from := call.asked.forLead()
			require.Nil(t, asked, "what rendered into the prompt isn't what the user wrote")
			require.Empty(t, from)
		})
	}
}

func TestAPromptWithNothingTypedIsAskedItsRenderedTextCollapsed(t *testing.T) {
	t.Parallel()
	skill := skills.FormatContentXML("tally-release", "Cut a release of tally.")
	expansion := commands.FormatExpansionXML("/review ferry", "", "Review ferry's open PR carefully.")
	tests := map[string]struct {
		prompt string
		want   string
	}{
		"plain":               {prompt: "Ship tidepool", want: "Ship tidepool"},
		"a skill":             {prompt: skill + "\n\nShip it", want: "Using skill: tally-release\n\nShip it"},
		"a command expansion": {prompt: expansion, want: "/review ferry"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &askedRun{}

			r.beginPrompt(tc.prompt, nil, "msg-1", time.UnixMilli(3))

			asked, _ := r.forLead()
			require.Equal(t, tc.want, asked.Text)
		})
	}
}

func TestAnAgentWrittenPromptAsksNothing(t *testing.T) {
	t.Parallel()
	call := submittedRun(t, "Ship tally", QueuedInput{Text: "Ship tally", Untyped: true})

	call.asked.beginPrompt(call.Prompt, nil, "msg-1", time.UnixMilli(3))

	asked, from := call.asked.forLead()
	require.Nil(t, asked, "an agent's prompt isn't what the user asked")
	require.Empty(t, from)
}

// chiefRuns makes f's chief record each run's call on the channel it
// returns.
func chiefRuns(f *leadQuestionFixture) <-chan SessionAgentCall {
	calls := make(chan SessionAgentCall, 1)
	orch := newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls <- call
		return agentResultWithText("ok"), nil
	})
	orch.model.ModelCfg.Model = reloadTestModel
	f.c.setOrchestratorForTest(orch)
	return calls
}

func nextRun(t *testing.T, calls <-chan SessionAgentCall) SessionAgentCall {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("the chief never ran")
		return SessionAgentCall{}
	}
}

func TestAMessageAboutALeadIsAskedAsAPrompt(t *testing.T) {
	t.Parallel()
	tests := map[string]func(t *testing.T, f *leadQuestionFixture){
		"sent to a stopped lead": func(t *testing.T, f *leadQuestionFixture) {
			got, err := f.c.MessageLead(t.Context(), f.leadID, "Also cover the docs", MessageLeadOptions{})
			require.NoError(t, err)
			require.Equal(t, LeadMessageToChief, got.Delivered)
		},
		"left unread when the lead finished": func(t *testing.T, f *leadQuestionFixture) {
			lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "finishing", func(error) {})
			require.NoError(t, err)
			t.Cleanup(func() { f.c.leases.release(lease) })
			require.NoError(t, f.c.steerLead(f.leadID, "Also cover the docs", MessageLeadOptions{}))
			f.c.finaliseLease(t.Context(), &taskCall{lease: lease, handle: f.handle, params: subAgentParams{SessionID: f.chief.ID}}, nil)
		},
	}
	for name, send := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			calls := chiefRuns(f)

			send(t, f)

			call := nextRun(t, calls)
			require.True(t, strings.HasPrefix(call.Prompt, "About "+f.handle+": "), "the chief still reads which lead it's about")
			call.asked.beginPrompt(call.Prompt, nil, "msg-1", time.UnixMilli(3))
			asked, from := call.asked.forLead()
			require.Equal(t, &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: "Also cover the docs", At: 3, ChiefMessageID: "msg-1"}, asked)
			require.Empty(t, from)
		})
	}
}

func TestAnUntypedMessageAboutALeadAsksNothing(t *testing.T) {
	t.Parallel()
	untyped := MessageLeadOptions{Untyped: true}
	tests := map[string]func(t *testing.T, f *leadQuestionFixture){
		"sent to a stopped lead": func(t *testing.T, f *leadQuestionFixture) {
			got, err := f.c.MessageLead(t.Context(), f.leadID, "Rename it after the domain", untyped)
			require.NoError(t, err)
			require.Equal(t, LeadMessageToChief, got.Delivered)
		},
		"left unread when the lead finished": func(t *testing.T, f *leadQuestionFixture) {
			lease, err := f.c.leases.acquire(f.leadID, f.chief.ID, "finishing", func(error) {})
			require.NoError(t, err)
			t.Cleanup(func() { f.c.leases.release(lease) })
			require.NoError(t, f.c.steerLead(f.leadID, "Rename it after the domain", untyped))
			f.c.finaliseLease(t.Context(), &taskCall{lease: lease, handle: f.handle, params: subAgentParams{SessionID: f.chief.ID}}, nil)
		},
	}
	for name, send := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLeadQuestionFixture(t)
			calls := chiefRuns(f)

			send(t, f)

			call := nextRun(t, calls)
			require.True(t, strings.HasPrefix(call.Prompt, "About "+f.handle+": "))
			call.asked.beginPrompt(call.Prompt, nil, "msg-1", time.UnixMilli(3))
			asked, from := call.asked.forLead()
			require.Nil(t, asked, "the user didn't type it")
			require.Empty(t, from)
		})
	}
}

func TestAForwardedPromptIsAskedWithoutItsPrefix(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		prompt    string
		forwarded bool
		want      string
	}{
		"a forward":                 {prompt: "About tidepool-sync: also the docs", forwarded: true, want: "also the docs"},
		"a forward naming @handle":  {prompt: "About @tidepool-sync: also the docs", forwarded: true, want: "also the docs"},
		"a fallback handle":         {prompt: "About lead-0a1b: retry it", forwarded: true, want: "retry it"},
		"not at the start":          {prompt: "Ship it\nAbout tidepool-sync: later", forwarded: true, want: "Ship it\nAbout tidepool-sync: later"},
		"words before the colon":    {prompt: "About the docs: cover them", forwarded: true, want: "About the docs: cover them"},
		"a prompt that's only that": {prompt: "About tally:", forwarded: true, want: "About tally:"},
		"typed, not forwarded":      {prompt: "About tidepool-sync: also the docs", want: "About tidepool-sync: also the docs"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			call := submittedRun(t, tc.prompt, QueuedInput{Text: tc.prompt, Forwarded: tc.forwarded})

			call.asked.beginPrompt(call.Prompt, nil, "msg-1", time.UnixMilli(3))

			asked, _ := call.asked.forLead()
			require.Equal(t, tc.want, asked.Text)
		})
	}
}

func TestAQuotedPromptIsAskedOnlyWhatWasWrittenUnderItsQuotes(t *testing.T) {
	t.Parallel()
	mockPNG := []message.Attachment{{FileName: "mock.png", MimeType: "image/png", Content: []byte("x")}}
	tests := map[string]struct {
		prompt      string
		attachments []message.Attachment
		want        string
	}{
		"a quoted report":         {prompt: "About @tally-lint (report):\n\n> Fixed.\n\nmine", want: "mine"},
		"a heading without @":     {prompt: "About tally-lint (report):\n\n> Fixed.\n\nmine", want: "About tally-lint (report):\n\n> Fixed.\n\nmine"},
		"a version, not a handle": {prompt: "About tally (v2): fix it\n\nAlso X", want: "About tally (v2): fix it\n\nAlso X"},
		"a reply quote":           {prompt: "> Fixed.\n> Shipped.\n\nmine", want: "mine"},
		"a reply quote alone":     {prompt: "> Fixed.\n>\n> Shipped.", want: ""},
		"a reply quote under an item": {
			prompt: "About @tally-lint (report):\n\n> r\n\nYou wrote:\n\n> chief\n> says\n\nmine", want: "mine",
		},
		"an item under a reply quote": {
			prompt: "You wrote:\n\n> chief\n\nAbout @tally-lint (report):\n\n> r\n\n> more\n\nmine", want: "mine",
		},
		"a reply quote heading alone": {prompt: "You wrote:\n\n> chief", want: ""},
		"you wrote mid-line":          {prompt: "You wrote: the docs\n\nmine", want: "You wrote: the docs\n\nmine"},
		"stacked quotes":              {prompt: "About @ferry-sync (report):\n\n> b\n\nAbout @tally-lint (report):\n\n> first\n> second\n\nmine", want: "mine"},
		"a quote with a blank line":   {prompt: "About @tally-lint (ask q4):\n\n> one\n>\n> two\n\nShip it\n> and this", want: "Ship it\n> and this"},
		"attachments under a quote":   {prompt: "About @tally-lint (report):\n\n> Fixed.\n\nMatch this", attachments: mockPNG, want: "Match this\nAttached: mock.png"},
		"a heading mid-prompt":        {prompt: "Look\n\nAbout @tally-lint (report):\n\n> Fixed.", want: "Look\n\nAbout @tally-lint (report):\n\n> Fixed."},
		"words for a handle":          {prompt: "About the docs (all):\n\n> x\n\ny", want: "About the docs (all):\n\n> x\n\ny"},
		"a discussed item":            {prompt: "About @tally-lint (done): Add lint rules for deploy owners\n\nShip it", want: "Ship it"},
		"a discussed ask":             {prompt: "About @chief (ask q61): Point ferry at v0.1.1?\n\nYes", want: "Yes"},
		"a discussed item alone":      {prompt: "About @ferry-sync (report): ship it", want: ""},
		"a snippet with brackets":     {prompt: "About @tally-lint (done): Fix (the) bug\n\nmine", want: "mine"},
		"a comparison, not a quote":   {prompt: ">=1.22 is required, bump go.mod\nthen tidy", want: ">=1.22 is required, bump go.mod\nthen tidy"},
		"a quote under spaces":        {prompt: "   \n> Fixed.\n\nmine", want: "mine"},
		"spaces between heading and quote": {
			prompt: "About @tally-lint (report):\n \t\n> Fixed.\n  \nmine", want: "mine",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &askedRun{}

			r.beginPrompt(tc.prompt, tc.attachments, "msg-1", time.UnixMilli(3))

			asked, _ := r.forLead()
			if tc.want == "" {
				require.Nil(t, asked)
				return
			}
			require.NotNil(t, asked)
			require.Equal(t, tc.want, asked.Text)
		})
	}
}

func TestAPromptWithNothingWrittenAsksNothing(t *testing.T) {
	t.Parallel()
	mockPNG := []message.Attachment{{FileName: "mock.png", MimeType: "image/png", Content: []byte("x")}}
	tests := map[string]struct {
		prompt      string
		attachments []message.Attachment
	}{
		"only a quote":             {prompt: "About @tally-lint (report):\n\n> Fixed.\n\n"},
		"only a quote, no newline": {prompt: "About @tally-lint (report):\n\n> Fixed."},
		"a quote and attachments":  {prompt: "About @tally-lint (report):\n\n> Fixed.\n\n \n", attachments: mockPNG},
		"only attachments":         {prompt: "", attachments: mockPNG},
		"only whitespace":          {prompt: " \n\t"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &askedRun{}

			r.beginPrompt(tc.prompt, tc.attachments, "msg-1", time.UnixMilli(3))

			asked, from := r.forLead()
			require.Nil(t, asked)
			require.Empty(t, from)
		})
	}
}

func TestAPromptARestartCarriedAsksNothing(t *testing.T) {
	t.Parallel()
	c, env, _, store := newRestartCoordinator(t)
	calls := make(chan SessionAgentCall, 1)
	c.setOrchestratorForTest(newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		calls <- call
		return agentResultWithText("ok"), nil
	}))
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, store.CarryPrompts(t.Context(), c.restarts.self, []restart.Prompt{{SessionID: sess.ID, Prompt: "Ship tally", Text: "Ship tally"}}))

	require.NoError(t, c.ResumeAfterRestart(t.Context()))

	var call SessionAgentCall
	select {
	case call = <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("the carried prompt never ran")
	}
	call.asked.beginPrompt(call.Prompt, nil, "msg-1", time.UnixMilli(3))
	asked, from := call.asked.forLead()
	require.Nil(t, asked, "the carry lost whether an agent wrote it or it answered an ask")
	require.Empty(t, from)
}

func TestWhatWasTypedReachesALeadStartedInTheRun(t *testing.T) {
	t.Parallel()
	c, chief, store := newChiefBackgroundCoordinator(t)
	c.cfg.Overrides().ChiefSessionID = chief.ID
	probe, seen := askedProbe(nil)
	chiefAgent := jobEventsAgent(fakeEnv{sessions: c.sessions}, c.messages, &dispatchModel{toolName: "probe"}, store, probe)
	done := make(chan error, 1)
	// The real agent runs in a context of its own: the coordinator's
	// carries its admission's claim on the session.
	orch := newMockAgent(reloadTestProvider, 1000, func(_ context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
		call.NonInteractive = true
		result, err := chiefAgent.Run(dispatchCtx(t), call)
		done <- err
		return result, err
	})
	orch.model.ModelCfg.Model = reloadTestModel
	c.setOrchestratorForTest(orch)
	typed := "About @tally-lint (report):\n\n> Fixed the lint.\n\nShip the CSV export"
	skill := skills.FormatContentXML("tally-release", "Cut a release of tally.")
	notes := []message.Attachment{{FileName: "notes.md", MimeType: "text/markdown", Content: []byte("Columns: date, total")}}

	_, err := c.SubmitInput(t.Context(), chief.ID, skill+"\n\n"+typed, QueuedInput{Text: typed, Attachments: notes, Skills: []string{"tally-release"}})
	require.NoError(t, err)

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the prompt never ran")
	}
	got := seen()
	require.Len(t, got, 1)
	require.Empty(t, got[0].from)
	require.NotNil(t, got[0].asked)
	require.Equal(t, session.LeadAskedPrompt, got[0].asked.Kind)
	require.Equal(t, "Ship the CSV export\nAttached: notes.md", got[0].asked.Text)
	msgs, err := c.messages.List(t.Context(), chief.ID)
	require.NoError(t, err)
	require.Equal(t, message.User, msgs[0].Role)
	require.Equal(t, msgs[0].ID, got[0].asked.ChiefMessageID)
}

// askedStepModel is a replyModel that records, at each step, what a lead
// started then would be asked.
type askedStepModel struct {
	*replyModel
	mu   sync.Mutex
	seen []askedSeen
}

func (m *askedStepModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	asked, from := askedRunOf(ctx).forLead()
	m.mu.Lock()
	m.seen = append(m.seen, askedSeen{asked: asked, from: from})
	m.mu.Unlock()
	return m.replyModel.Stream(ctx, call)
}

func TestADiagramFixRunsLeadsAreAskedNothing(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Chief", t.TempDir())
	require.NoError(t, err)
	model := &askedStepModel{replyModel: &replyModel{replies: []string{brokenDiagramReply, fixedDiagramReply}}}
	cfg := catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 10000}
	a := NewSessionAgent(SessionAgentOptions{
		LargeModel:    Model{Model: model, CatwalkCfg: cfg},
		SmallModel:    Model{Model: &replyModel{replies: []string{"title"}}, CatwalkCfg: cfg},
		SystemPrompt:  "system",
		IsYolo:        true,
		Sessions:      env.sessions,
		Messages:      env.messages,
		CheckDiagrams: true,
	}).(*sessionAgent)

	_, err = a.Run(t.Context(), SessionAgentCall{SessionID: sess.ID, Prompt: "Draw tally's export flow", asked: &askedRun{}})
	require.NoError(t, err)
	a.WaitBackgroundJobs()

	model.mu.Lock()
	defer model.mu.Unlock()
	require.Len(t, model.seen, 2)
	require.NotNil(t, model.seen[0].asked, "the user's run")
	require.Equal(t, askedSeen{}, model.seen[1], "the harness wrote the fix's prompt")
}
