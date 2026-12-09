package model

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

var (
	upKey     = tea.KeyPressMsg{Code: tea.KeyUp}
	downKey   = tea.KeyPressMsg{Code: tea.KeyDown}
	deleteKey = tea.KeyPressMsg{Code: tea.KeyDelete}
)

func userSteer(id, text string) agent.PendingSteer {
	return agent.PendingSteer{ID: id, Text: text, From: agent.SteerFromUser}
}

// queueRow returns the footer line that contains text.
func (s *steerFixture) queueRow(t *testing.T, text string) string {
	t.Helper()
	for _, line := range strings.Split(s.footer(120), "\n") {
		if strings.Contains(line, text) {
			return line
		}
	}
	t.Fatalf("no row with %q in\n%s", text, s.footer(120))
	return ""
}

func TestQueuedMessagesShowAsRows(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{
		userSteer("s1", "also skip the windows path"),
		{ID: "s2", Text: "answer to q7", From: agent.SteerFromChief, QuestionID: 7},
		userSteer("s3", "and the tests\nsecond line"),
	}

	require.Contains(t, s.queueRow(t, "windows path"), "◌ 1  also skip the windows path")
	require.Contains(t, s.queueRow(t, "q7"), "(from chief) answer to q7")
	require.Contains(t, s.queueRow(t, "the tests"), "◌ 2  and the tests")
	require.NotContains(t, s.footer(120), "second line")
}

func TestQueueShowsThreeRowsAndSumsTheRest(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		s.ws.queued["msg$$child"] = append(s.ws.queued["msg$$child"], userSteer(id, "msg "+id))
	}
	footer := s.footer(120)
	require.Contains(t, footer, "+2 more")
	require.Equal(t, subagentSteerFixedLines+4+1, s.f.DrillInFooter().Lines())
}

func TestUpSelectsTheNewestOwnRowAndDeleteRemovesIt(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{
		userSteer("s1", "first"),
		userSteer("s2", "second"),
		{ID: "s3", Text: "from the chief", From: agent.SteerFromChief},
	}

	s.press(tabKey, upKey)
	require.Contains(t, s.queueRow(t, "second"), "›")
	require.NotContains(t, s.queueRow(t, "first"), "›")
	require.Contains(t, s.footer(200), "enter take back • del remove • ↓ input")

	s.press(deleteKey)
	require.Equal(t, []agent.PendingSteer{userSteer("s1", "first"), {ID: "s3", Text: "from the chief", From: agent.SteerFromChief}}, s.ws.queued["msg$$child"])
	require.Empty(t, s.f.input.Value())
}

func TestEnterTakesTheSelectedRowBackIntoTheInput(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("s1", "first"), userSteer("s2", "second")}

	s.press(tabKey, upKey, upKey)
	require.Contains(t, s.queueRow(t, "first"), "›", "↑ moves to the older row")
	s.press(steerEnter)

	require.Equal(t, "first", s.f.input.Value())
	require.Equal(t, []agent.PendingSteer{userSteer("s2", "second")}, s.ws.queued["msg$$child"])
	require.Empty(t, s.ws.sent, "taking back sends nothing")
}

func TestDownPastTheNewestRowReturnsToTheInput(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("s1", "first"), userSteer("s2", "second")}

	s.press(tabKey, upKey, upKey, downKey)
	require.Contains(t, s.queueRow(t, "second"), "›")
	s.press(downKey)
	require.NotContains(t, s.footer(120), "›")
}

func TestTypingDeselectsAndTypesIntoTheInput(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("s1", "first")}

	s.press(tabKey, upKey)
	s.press(typeKeys("x")...)
	require.Equal(t, "x", s.f.input.Value())
	require.NotContains(t, s.footer(120), "›")
	require.Len(t, s.ws.queued["msg$$child"], 1)
}

func TestUpWithADraftOrNoOwnRowsStaysInTheInput(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{{ID: "s1", Text: "chief", From: agent.SteerFromChief}}

	s.press(tabKey, upKey)
	require.NotContains(t, s.footer(120), "›", "the chief's rows are read-only")

	s.ws.queued["msg$$child"] = append(s.ws.queued["msg$$child"], userSteer("s2", "mine"))
	s.press(typeKeys("draft")...)
	s.press(upKey)
	require.NotContains(t, s.footer(120), "›", "↑ in a draft moves the cursor")
}

func TestRemovingADeliveredRowSaysSo(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("s1", "first")}
	s.press(tabKey, upKey)
	s.ws.queued["msg$$child"] = nil

	infos, _ := s.press(deleteKey)
	require.Empty(t, infos, "a row that's gone is no longer selected")

	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("s1", "first")}
	s.press(upKey)
	s.f.ws = deliveringWorkspace{s.ws}
	infos, _ = s.press(steerEnter)
	require.Len(t, infos, 1)
	require.Equal(t, util.InfoTypeWarn, infos[0].Type)
	require.Contains(t, infos[0].Msg, "already delivered")
	require.Empty(t, s.f.input.Value())
}

// deliveringWorkspace has delivered every message by the time it's taken
// back.
type deliveringWorkspace struct{ *steerTestWorkspace }

func (deliveringWorkspace) AgentTakeBackSubagentSteer(string, string) (string, error) {
	return "", agent.ErrSteerDelivered
}

func TestFocusedHelpOffersTheQueueOnlyWithOwnRows(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.press(tabKey)
	require.NotContains(t, s.footer(200), "↑ queued")

	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("s1", "first")}
	require.Contains(t, s.footer(200), "↑ queued")
}

func TestRemovingARowTheLeaseRefusesSaysWhy(t *testing.T) {
	t.Parallel()
	s := newSteerFixture(t)
	s.ws.queued["msg$$child"] = []agent.PendingSteer{userSteer("s1", "first")}
	s.f.ws = refusingRemoval{s.ws}
	s.press(tabKey, upKey)

	infos, _ := s.press(deleteKey)
	require.Equal(t, []util.InfoMsg{{Type: util.InfoTypeWarn, Msg: "Not removed: the lease is closed"}}, infos)
}

type refusingRemoval struct{ *steerTestWorkspace }

func (refusingRemoval) AgentRemoveSubagentSteer(string, string) error {
	return errors.New("the lease is closed")
}
