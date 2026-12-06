package model

import (
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/ui/notification"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

type recordingBackend struct{ sent []notification.Notification }

func (b *recordingBackend) Send(n notification.Notification) error {
	b.sent = append(b.sent, n)
	return nil
}

func TestAFailedTurnRaisesADesktopNotification(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	backend := &recordingBackend{}
	m.notifyBackend = backend
	m.caps.ReportFocusEvents = true

	cmd := m.handleAgentNotification(notify.Notification{
		SessionID: "s", SessionTitle: "Fix login", Type: notify.TypeAgentFailed, Detail: "Request timed out",
	})
	require.NotNil(t, cmd)
	cmd()

	require.Equal(t, []notification.Notification{{
		Title:   "Anvil needs you",
		Message: `Turn failed in "Fix login": Request timed out`,
	}}, backend.sent)
}

func TestWaitingForTheNetworkIsShownInTheStatusBar(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()

	cmd := m.handleAgentNotification(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWait})
	require.NotNil(t, cmd)

	msg, ok := cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeWarn, msg.Type)
	require.Contains(t, msg.Msg, "resumes on its own")
	require.GreaterOrEqual(t, msg.TTL, 24*time.Hour, "it stays up until the network is back, however long someone is away")
}

func TestTheNetworkComingBackReplacesTheWaitingWarning(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	m.Update(m.handleAgentNotification(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWait})())

	cmd := m.handleAgentNotification(notify.Notification{SessionID: "s", Type: notify.TypeNetworkBack})
	require.NotNil(t, cmd)

	msg, ok := cmd().(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, util.InfoTypeInfo, msg.Type)
	require.Contains(t, msg.Msg, "back")
	require.Zero(t, msg.TTL, "the default TTL clears it")
}

func TestAnOlderMessagesExpiryDoesntClearTheWaitingWarning(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	older := util.NewInfoMsg("Copied")
	m.Update(older)
	waiting := m.handleAgentNotification(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWait})()
	m.Update(waiting)

	m.Update(util.ClearStatusMsg{Of: older})

	require.Equal(t, waiting, m.status.msg, "only the warning's own expiry, or a newer message, replaces it")
	m.Update(util.ClearStatusMsg{Of: waiting.(util.InfoMsg)})
	require.True(t, m.status.msg.IsEmpty())
}

func TestAFailedTurnsNotificationKeepsALongErrorShort(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	backend := &recordingBackend{}
	m.notifyBackend = backend
	m.caps.ReportFocusEvents = true

	m.handleAgentNotification(notify.Notification{
		SessionTitle: "Fix", Type: notify.TypeAgentFailed, Detail: "Provider Error: " + strings.Repeat("x", 2000) + "\nmore",
	})()

	require.Len(t, backend.sent, 1)
	require.LessOrEqual(t, len([]rune(backend.sent[0].Message)), 200)
	require.True(t, strings.HasSuffix(backend.sent[0].Message, "…"))
	require.NotContains(t, backend.sent[0].Message, "\n")
}

func TestTheWaitingWarningNamesTheSessionAndGoesWhenTheWaitStops(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	waiting := m.handleAgentNotification(notify.Notification{SessionID: "s", SessionTitle: "Fix login", Type: notify.TypeNetworkWait})()
	require.Contains(t, waiting.(util.InfoMsg).Msg, `"Fix login"`)
	m.Update(waiting)

	m.Update(m.handleAgentNotification(notify.Notification{SessionID: "s", SessionTitle: "Fix login", Type: notify.TypeNetworkWaitStopped})())

	require.True(t, m.status.msg.IsEmpty(), "a cancelled wait leaves no warning behind")
}

func TestARetryWaitShowsForAsLongAsItLasts(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()

	msg := m.handleAgentNotification(notify.Notification{SessionID: "s", SessionTitle: "Fix", Type: notify.TypeRetryWait, Wait: 2 * time.Minute})().(util.InfoMsg)

	require.Equal(t, util.InfoTypeWarn, msg.Type)
	require.Equal(t, `The provider failed in "Fix". Retrying in 2m0s.`, msg.Msg)
	require.Equal(t, 2*time.Minute, msg.TTL)
}

func TestARepeatedWaitingWarningIsntShownAgainWhileItsUp(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	wait := notify.Notification{SessionID: "s", SessionTitle: "Fix", Type: notify.TypeNetworkWait}
	m.Update(m.handleAgentNotification(wait)())

	require.Nil(t, m.handleAgentNotification(wait), "each showing starts a week-long expiry timer")
}

func TestOneSessionsNetworkComingBackLeavesAnothersWarning(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	m.Update(m.handleAgentNotification(notify.Notification{SessionID: "b", SessionTitle: "B", Type: notify.TypeNetworkWait})())

	require.Nil(t, m.handleAgentNotification(notify.Notification{SessionID: "a", SessionTitle: "A", Type: notify.TypeNetworkBack}))
	require.Contains(t, m.status.msg.Msg, `"B"`)
}

func TestAWaitThatDragsOnRaisesADesktopNotification(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	backend := &recordingBackend{}
	m.notifyBackend = backend
	m.caps.ReportFocusEvents = true

	m.handleAgentNotification(notify.Notification{SessionTitle: "Fix", Type: notify.TypeNetworkStuck, Detail: "api.anthropic.com"})()

	require.Equal(t, []notification.Notification{{
		Title:   "Anvil can't reach api.anthropic.com",
		Message: `"Fix" is still waiting. Check the network, or the provider's URL if the network is fine.`,
	}}, backend.sent)
}

func TestTheWaitingWarningReadsWellWithoutATitle(t *testing.T) {
	t.Parallel()
	require.Equal(t, "Lost the network. Anvil resumes on its own once it's back; esc stops it.", networkWaitMsg("").Msg)
}
