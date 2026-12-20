package model

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/ui/notification"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/stretchr/testify/require"
)

func event(n notify.Notification) pubsub.Event[notify.Notification] {
	return pubsub.Event[notify.Notification]{Type: pubsub.CreatedEvent, Payload: n}
}

// observe offers msg to f and, as UI would, offers back the status
// message its command produces, returning that message.
func observe(t *testing.T, f *awayNotices, msg tea.Msg) tea.Msg {
	t.Helper()
	cmd := f.Observe(msg)
	if cmd == nil {
		return nil
	}
	out := cmd()
	if info, ok := out.(util.InfoMsg); ok {
		require.Nil(t, f.Observe(info))
	}
	return out
}

func TestAFailedRunRaisesOneShortDesktopNotification(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		title, err, want string
	}{
		"titled":   {title: "Fix login", err: "Request timed out", want: `Turn failed in "Fix login": Request timed out`},
		"untitled": {err: "Request timed out", want: "Turn failed: Request timed out"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := &fakeHost{}
			f := newAwayNotices(host)

			observe(t, f, event(notify.Notification{SessionID: "s", SessionTitle: tc.title, Type: notify.TypeRunFailed, Error: tc.err}))

			require.Equal(t, []notification.Notification{{Title: "Anvil needs you", Message: tc.want}}, host.notified)
		})
	}
}

func TestAFailedRunsNotificationKeepsALongErrorShort(t *testing.T) {
	t.Parallel()
	host := &fakeHost{}
	f := newAwayNotices(host)

	observe(t, f, event(notify.Notification{SessionTitle: "Fix", Type: notify.TypeRunFailed, Error: "Provider Error: " + strings.Repeat("x", 2000) + "\nmore"}))

	require.Len(t, host.notified, 1)
	require.LessOrEqual(t, len([]rune(host.notified[0].Message)), failureNotificationWidth)
	require.True(t, strings.HasSuffix(host.notified[0].Message, "…"))
	require.NotContains(t, host.notified[0].Message, "\n")
}

func TestAHeldWakeRaisesADesktopNotificationSayingWhy(t *testing.T) {
	t.Parallel()
	host := &fakeHost{}
	f := newAwayNotices(host)

	observe(t, f, event(notify.Notification{SessionID: "s", SessionTitle: "Chief", Type: notify.TypeWakeHeld, Detail: "wake budget"}))

	require.Equal(t, []notification.Notification{{
		Title:   "Anvil needs you",
		Message: `A lead's question is waiting in "Chief": the chief's wake was held (wake budget).`,
	}}, host.notified)
}

func TestANetworkWaitStaysUpUntilItEnds(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})

	shown := observe(t, f, event(notify.Notification{SessionID: "s", SessionTitle: "Fix", Type: notify.TypeNetworkWait})).(util.InfoMsg)

	require.Equal(t, util.InfoTypeWarn, shown.Type)
	require.Equal(t, `Lost the network in "Fix". Anvil resumes on its own once it's back; esc stops it.`, shown.Msg)
	require.GreaterOrEqual(t, shown.TTL, 24*time.Hour)
	require.Nil(t, observe(t, f, event(notify.Notification{SessionID: "s", SessionTitle: "Fix", Type: notify.TypeNetworkWait})),
		"each showing starts an expiry timer, so a repeat isn't shown again")

	back := observe(t, f, event(notify.Notification{SessionID: "s", Type: notify.TypeNetworkBack})).(util.InfoMsg)
	require.Equal(t, "The network is back. Resuming.", back.Msg)
}

func TestANetworkWaitComesBackAfterAnotherMessageReplacedIt(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})
	wait := event(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWait})
	observe(t, f, wait)

	observe(t, f, util.NewInfoMsg("Copied"))

	shown, ok := observe(t, f, wait).(util.InfoMsg)
	require.True(t, ok)
	require.Equal(t, "Lost the network. Anvil resumes on its own once it's back; esc stops it.", shown.Msg)
}

func TestSeveralSessionsWaitingShareOneWarning(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})
	observe(t, f, event(notify.Notification{SessionID: "a", SessionTitle: "A", Type: notify.TypeNetworkWait}))

	shown := observe(t, f, event(notify.Notification{SessionID: "b", SessionTitle: "B", Type: notify.TypeNetworkWait})).(util.InfoMsg)
	require.Contains(t, shown.Msg, "2 sessions")
	require.Nil(t, observe(t, f, event(notify.Notification{SessionID: "a", SessionTitle: "A", Type: notify.TypeNetworkWait})),
		"the sessions' repeats don't take turns in the status bar")

	left := observe(t, f, event(notify.Notification{SessionID: "a", Type: notify.TypeNetworkBack})).(util.InfoMsg)
	require.Contains(t, left.Msg, `"B"`, "one session's network coming back leaves the other's warning")
}

func TestAStoppedWaitClearsItsWarning(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})
	shown := observe(t, f, event(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWait})).(util.InfoMsg)

	got := observe(t, f, event(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWaitStopped}))

	require.Equal(t, util.ClearStatusMsg{Of: shown}, got)
}

func TestAWaitThatDragsOnRaisesADesktopNotification(t *testing.T) {
	t.Parallel()
	host := &fakeHost{}
	f := newAwayNotices(host)

	observe(t, f, event(notify.Notification{SessionTitle: "Fix", Type: notify.TypeNetworkStuck, Detail: "api.anthropic.com"}))

	require.Equal(t, []notification.Notification{{
		Title:   "Anvil can't reach api.anthropic.com",
		Message: `"Fix" is still waiting. Check the network, or the provider's URL if the network is fine.`,
	}}, host.notified)
}

func TestARetryWaitShowsForAsLongAsItLasts(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})

	msg := observe(t, f, event(notify.Notification{SessionID: "s", SessionTitle: "Fix", Type: notify.TypeRetryWait, Wait: 2 * time.Minute})).(util.InfoMsg)

	require.Equal(t, util.InfoTypeWarn, msg.Type)
	require.Equal(t, `The provider failed in "Fix". Retrying in 2m0s.`, msg.Msg)
	require.Equal(t, 2*time.Minute, msg.TTL)
}

func TestUIRoutesAgentNotificationsToTheAwayNotices(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	m.features.register(newAwayNotices(uiHost{m}))

	_, cmd := m.Update(event(notify.Notification{SessionID: "s", SessionTitle: "Fix", Type: notify.TypeNetworkWait}))
	require.NotNil(t, cmd)
	m.Update(drainInfo(t, cmd))

	require.Contains(t, m.status.msg.Msg, "Lost the network")
}

func TestAnOlderMessagesExpiryDoesntClearANewerOne(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()
	older := util.NewInfoMsg("Copied")
	m.Update(older)
	newer := util.InfoMsg{Type: util.InfoTypeWarn, Msg: "Lost the network.", TTL: time.Hour}
	m.Update(newer)

	m.Update(util.ClearStatusMsg{Of: older})

	require.Equal(t, newer, m.status.msg, "only its own expiry, or a newer message, replaces it")
	m.Update(util.ClearStatusMsg{Of: newer})
	require.True(t, m.status.msg.IsEmpty())
}

// drainInfo runs cmd, batches included, and returns the status message it
// produced.
func drainInfo(t *testing.T, cmd tea.Cmd) util.InfoMsg {
	t.Helper()
	pending := []tea.Cmd{cmd}
	for len(pending) > 0 {
		next := pending[0]
		pending = pending[1:]
		if next == nil {
			continue
		}
		switch msg := next().(type) {
		case util.InfoMsg:
			return msg
		case tea.BatchMsg:
			pending = append(pending, msg...)
		}
	}
	t.Fatal("no status message")
	return util.InfoMsg{}
}

func TestAWaitsEndClearsItsWarningEvenIfAnotherMessageWasBetween(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})
	cmd := f.Observe(event(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWait}))
	shown := cmd().(util.InfoMsg)
	f.Observe(util.NewInfoMsg("Copied"))
	f.Observe(shown)

	got := observe(t, f, event(notify.Notification{SessionID: "s", Type: notify.TypeNetworkWaitStopped}))

	require.Equal(t, util.ClearStatusMsg{Of: shown}, got, "a message between the warning and its delivery mustn't leave it up for a week")
}

func TestACutShortRetryWaitClearsItsNotice(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})
	wait := notify.Notification{SessionID: "s", SessionTitle: "Fix", Type: notify.TypeRetryWait, Wait: 10 * time.Minute}
	shown := observe(t, f, event(wait)).(util.InfoMsg)

	wait.Type = notify.TypeRetryWaitStopped
	got := observe(t, f, event(wait))

	require.Equal(t, util.ClearStatusMsg{Of: shown}, got)
}

func TestAnUpdateNoticeGoesThroughTheStatusMessage(t *testing.T) {
	t.Parallel()
	m := newSplitTestUI()

	_, cmd := m.Update(app.UpdateAvailableMsg{CurrentVersion: "1.0.0", LatestVersion: "1.1.0"})

	msg := drainInfo(t, cmd)
	require.Equal(t, util.InfoTypeUpdate, msg.Type, "features see every status change only when each one is a message")
}

func TestOneSessionsCutShortRetryLeavesAnothersNotice(t *testing.T) {
	t.Parallel()
	f := newAwayNotices(&fakeHost{})
	observe(t, f, event(notify.Notification{SessionID: "a", Type: notify.TypeRetryWait, Wait: time.Minute}))
	observe(t, f, event(notify.Notification{SessionID: "b", Type: notify.TypeRetryWait, Wait: time.Minute}))

	require.Nil(t, observe(t, f, event(notify.Notification{SessionID: "a", Type: notify.TypeRetryWaitStopped})),
		"b's notice is the one showing, and b is still waiting")
}
