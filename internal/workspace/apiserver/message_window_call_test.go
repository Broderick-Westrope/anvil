package apiserver_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

type threeRunLead struct {
	id                   string
	first, second, third []message.Message
}

func newThreeRunLead(t *testing.T, h *harness) threeRunLead {
	t.Helper()
	l := threeRunLead{id: resumedLead(t, h, "msg-2$$call-2", "msg-3$$call-3")}
	l.first = chatTurn(t, h, l.id, "c1", "one")
	l.second = append(l.second, appendInjection(t, h, l.id, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-2$$call-2", Text: "check the pool",
	}))
	l.second = append(l.second, chatTurn(t, h, l.id, "c2", "two")...)
	l.second = append(l.second, chatTurn(t, h, l.id, "c3", "three")...)
	l.third = append(l.third, appendInjection(t, h, l.id, message.InjectionContent{
		Source: message.InjectionSourceOrchestrator, Kind: message.InjectionKindResume, CallID: "msg-3$$call-3", Text: "ship it",
	}))
	l.third = append(l.third, chatTurn(t, h, l.id, "c4", "four")...)
	return l
}

func TestACallsWindowPagesBackThroughOnlyItsMessages(t *testing.T) {
	h := startChief(t)
	l := newThreeRunLead(t, h)
	params := map[string]any{"session_id": l.id, "call_id": "msg-2$$call-2", "limit": 4}

	newest := branchWindow(t, h, params)
	params["before"] = newest.Messages[0].ID
	middle := branchWindow(t, h, params)
	params["before"] = middle.Messages[0].ID
	oldest := branchWindow(t, h, params)

	require.Equal(t, ids(l.second[5:]), wireIDs(newest.Messages))
	require.True(t, newest.HasEarlier)
	require.Equal(t, ids(l.second[1:5]), wireIDs(middle.Messages))
	require.True(t, middle.HasEarlier)
	require.Equal(t, ids(l.second[:1]), wireIDs(oldest.Messages))
	require.False(t, oldest.HasEarlier)
}

func TestTheFirstCallsWindowHoldsOnlyItsMessages(t *testing.T) {
	h := startChief(t)
	l := newThreeRunLead(t, h)

	got := branchWindow(t, h, map[string]any{"session_id": l.id, "call_id": l.id, "limit": 100})

	require.Equal(t, ids(l.first), wireIDs(got.Messages))
	require.False(t, got.HasEarlier)
}

func TestACallsWindowPagedBeforeALaterRunEndsAtTheCallsLastMessage(t *testing.T) {
	h := startChief(t)
	l := newThreeRunLead(t, h)

	got := branchWindow(t, h, map[string]any{"session_id": l.id, "call_id": l.id, "limit": 3, "before": l.third[1].ID})

	require.Equal(t, ids(l.first[1:]), wireIDs(got.Messages))
	require.True(t, got.HasEarlier)
}

func TestACallsWholeBranchIsABadRequest(t *testing.T) {
	h := startChief(t)
	l := newThreeRunLead(t, h)

	_, err := h.client("gui").Call(t.Context(), "message.branch_path", map[string]any{"session_id": l.id, "call_id": l.id}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}

func TestAWindowOfACallNotAmongALeadsRunsIsABadRequest(t *testing.T) {
	h := startChief(t)
	l := newThreeRunLead(t, h)

	_, err := h.client("gui").Call(t.Context(), "message.branch_path", map[string]any{"session_id": l.id, "call_id": "call-elsewhere", "limit": 4}, nil)

	requireReason(t, err, api.ReasonBadRequest)
}
