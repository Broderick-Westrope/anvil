package model

import (
	"testing"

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
}
