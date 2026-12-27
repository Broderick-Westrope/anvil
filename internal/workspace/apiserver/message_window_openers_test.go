package apiserver_test

import (
	"encoding/json"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestAWindowSaysWhoOpenedEachRun(t *testing.T) {
	tests := map[string]struct {
		callID string
		inj    message.InjectionContent
		want   string
	}{
		"the chief's resume": {
			callID: "msg-2$$call-2",
			inj:    message.InjectionContent{Source: message.InjectionSourceOrchestrator, Text: "check the pool"},
			want:   "chief",
		},
		"the user's close": {
			callID: session.UserCloseMessagePrefix + "m$$close-1",
			inj:    message.InjectionContent{Source: message.InjectionSourceOrchestrator, Text: "close up"},
			want:   "you",
		},
		"the user's answer": {
			callID: "msg-2$$call-2",
			inj:    message.InjectionContent{Source: message.InjectionSourceOrchestrator, QuestionID: 4, ByUser: true, Text: "yes"},
			want:   "you",
		},
		"a job wake": {
			callID: agent.JobWakeMessagePrefix + "m$$wake-1",
			inj:    message.InjectionContent{Source: message.InjectionSourceOrchestrator, Text: "a job ended"},
			want:   "job",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := startChief(t)
			leadID := resumedLead(t, h, tc.callID)
			chatTurn(t, h, leadID, "c1", "one")
			tc.inj.Kind = message.InjectionKindResume
			tc.inj.CallID = tc.callID
			appendInjection(t, h, leadID, tc.inj)

			got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

			require.Len(t, got.Runs, 2)
			require.Equal(t, "brief", got.Runs[0].OpenedBy)
			require.Equal(t, tc.want, got.Runs[1].OpenedBy)
		})
	}
}

func appendNotice(t *testing.T, h *harness, sessionID, text string) {
	t.Helper()
	_, err := h.f.Messages.AppendToLeaf(h.f.Context, sessionID, message.CreateMessageParams{
		Role: message.User, MessageType: message.MessageTypeJobEvent, Parts: []message.ContentPart{message.TextContent{Text: text}},
	})
	require.NoError(t, err)
}

func TestARunsOpenerTextTakesOnlyAJobWakesFirstNotice(t *testing.T) {
	tests := map[string]struct {
		callID  string
		notices []string
		want    string
	}{
		"a job wake with a notice": {
			callID: agent.JobWakeMessagePrefix + "m$$wake-1", notices: []string{"Job 3 (go test) exited 0."}, want: "Job 3 (go test) exited 0.",
		},
		"a job wake with two notices": {
			callID: agent.JobWakeMessagePrefix + "m$$wake-1", notices: []string{"Job 3 exited 0.", "Job 4 exited 1."}, want: "Job 3 exited 0.",
		},
		"a job wake without a notice": {callID: agent.JobWakeMessagePrefix + "m$$wake-1", want: "resumed"},
		"the chief's resume":          {callID: "msg-2$$call-2", notices: []string{"Job 3 exited 0."}, want: "resumed"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := startChief(t)
			leadID := resumedLead(t, h, tc.callID)
			chatTurn(t, h, leadID, "c1", "one")
			appendInjection(t, h, leadID, message.InjectionContent{
				Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: tc.callID, Text: "resumed",
			})
			for _, notice := range tc.notices {
				appendNotice(t, h, leadID, notice)
			}
			chatTurn(t, h, leadID, "c2", "two")

			got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 3})

			require.Len(t, got.Runs, 2)
			require.Equal(t, tc.want, got.Runs[1].OpenerText)
		})
	}
}

func TestAJobWakesRunOpensWithNoNoticeFromALaterRun(t *testing.T) {
	tests := map[string]struct {
		wakeHoldsMore bool
	}{
		"right after the wake":  {},
		"after the wake's turn": {wakeHoldsMore: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			h := startChief(t)
			wake := agent.JobWakeMessagePrefix + "m$$wake-1"
			leadID := resumedLead(t, h, wake, "msg-3$$call-3")
			appendInjection(t, h, leadID, message.InjectionContent{
				Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: wake, Text: "a job ended",
			})
			if tc.wakeHoldsMore {
				chatTurn(t, h, leadID, "c1", "one")
			}
			appendInjection(t, h, leadID, message.InjectionContent{
				Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-3$$call-3", Text: "go on",
			})
			appendNotice(t, h, leadID, "Job 3 exited 0.")

			got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

			require.Len(t, got.Runs, 3)
			require.Equal(t, "a job ended", got.Runs[1].OpenerText)
		})
	}
}

func TestAWindowOfASessionWithoutRunsSendsThemEmpty(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)

	var got json.RawMessage
	_, err := c.Call(t.Context(), "message.branch_path", map[string]any{"session_id": sess.ID, "limit": 4}, &got)

	require.NoError(t, err)
	require.Contains(t, string(got), `"runs":[]`)
}

func TestARunOpensAtItsResumePastAnEarlierInjectionOfAnotherKind(t *testing.T) {
	h := startChief(t)
	leadID := resumedLead(t, h, "msg-2$$call-2")
	appendInjection(t, h, leadID, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindFollowUp, Text: "also check the docs",
	})
	chatTurn(t, h, leadID, "c1", "one")
	appendInjection(t, h, leadID, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-2$$call-2", Text: "go on",
	})

	got := branchWindow(t, h, map[string]any{"session_id": leadID, "limit": 10})

	require.Len(t, got.Runs, 2)
	require.Equal(t, "go on", got.Runs[1].OpenerText)
}
