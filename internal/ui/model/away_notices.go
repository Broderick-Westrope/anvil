package model

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent/notify"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/notification"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/charmbracelet/x/ansi"
)

// failureNotificationWidth is the longest a failed run's desktop
// notification gets: provider errors can carry a whole response body.
const failureNotificationWidth = 200

// networkWaitTTL keeps the network warning up until the wait ends, which
// replaces or clears it, however long that takes.
const networkWaitTTL = 7 * 24 * time.Hour

// awayNotices tells someone who stepped away what their sessions need: a
// desktop notification when a run fails, a provider stays unreachable or
// the chief's wake is held with a lead's question waiting,
// and the status bar while sessions wait for the network or a retry.
type awayNotices struct {
	host featureHost
	// waiting holds the title of each session waiting for the network.
	waiting map[string]string
	// shown is the network warning it last put up, until another status
	// message replaces it.
	shown util.InfoMsg
	// warning is the network warning it last put up, kept until the wait
	// ends so the end can clear it, whatever came between.
	warning util.InfoMsg
	// retries holds the retry notice it put up for each session waiting
	// to retry, and last is the session whose notice it put up last.
	retries map[string]util.InfoMsg
	last    string
}

func newAwayNotices(host featureHost) *awayNotices {
	return &awayNotices{host: host, waiting: map[string]string{}, retries: map[string]util.InfoMsg{}}
}

// Observe implements feature.
func (f *awayNotices) Observe(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case util.InfoMsg:
		if msg != f.shown {
			f.shown = util.InfoMsg{}
		}
	case pubsub.Event[notify.Notification]:
		return f.handle(msg.Payload)
	}
	return nil
}

func (f *awayNotices) handle(n notify.Notification) tea.Cmd {
	switch n.Type {
	case notify.TypeRunFailed:
		text := "Turn failed" + inSession(n.SessionTitle) + ": " + strings.Join(strings.Fields(n.Error), " ")
		return f.host.Notify(notification.Notification{
			Title:   "Anvil needs you",
			Message: ansi.Truncate(text, failureNotificationWidth, "…"),
		})
	case notify.TypeNetworkWait:
		f.waiting[n.SessionID] = n.SessionTitle
		return f.showWarning()
	case notify.TypeNetworkBack, notify.TypeNetworkWaitStopped:
		delete(f.waiting, n.SessionID)
		if len(f.waiting) > 0 {
			return f.showWarning()
		}
		warning := f.warning
		f.shown, f.warning = util.InfoMsg{}, util.InfoMsg{}
		if warning.IsEmpty() {
			return nil
		}
		if n.Type == notify.TypeNetworkBack {
			return util.ReportInfo("The network is back. Resuming.")
		}
		return util.CmdHandler(util.ClearStatusMsg{Of: warning})
	case notify.TypeWakeHeld:
		// The leads feature already toasts the question in the window; the
		// desktop notification is for someone away from it.
		return f.host.Notify(notification.Notification{
			Title:   "Anvil needs you",
			Message: "A lead's question is waiting" + inSession(n.SessionTitle) + ": the chief's wake was held (" + heldWording(session.WakeHeldReason(n.Detail)) + ").",
		})
	case notify.TypeNetworkStuck:
		subject := "A session"
		if n.SessionTitle != "" {
			subject = fmt.Sprintf("%q", n.SessionTitle)
		}
		return f.host.Notify(notification.Notification{
			Title:   "Anvil can't reach " + n.Detail,
			Message: subject + " is still waiting. Check the network, or the provider's URL if the network is fine.",
		})
	case notify.TypeRetryWait:
		retry := util.InfoMsg{
			Type: util.InfoTypeWarn,
			Msg:  fmt.Sprintf("The provider failed%s. Retrying in %s.", inSession(n.SessionTitle), n.Wait.Round(time.Second)),
			TTL:  n.Wait,
		}
		f.retries[n.SessionID], f.last = retry, n.SessionID
		return util.CmdHandler(retry)
	case notify.TypeRetryWaitStopped:
		retry, ok := f.retries[n.SessionID]
		delete(f.retries, n.SessionID)
		// Only the notice put up last can be showing.
		if !ok || n.SessionID != f.last {
			return nil
		}
		return util.CmdHandler(util.ClearStatusMsg{Of: retry})
	}
	return nil
}

// showWarning puts up the warning for the sessions waiting now, unless it
// is already up: each showing starts an expiry timer.
func (f *awayNotices) showWarning() tea.Cmd {
	msg := util.InfoMsg{Type: util.InfoTypeWarn, Msg: networkWarning(f.waiting), TTL: networkWaitTTL}
	if msg == f.shown {
		return nil
	}
	f.shown, f.warning = msg, msg
	return util.CmdHandler(msg)
}

// networkWarning words the warning for the sessions in waiting.
func networkWarning(waiting map[string]string) string {
	if len(waiting) > 1 {
		return fmt.Sprintf("Lost the network in %d sessions. Anvil resumes them on their own once it's back; esc stops one.", len(waiting))
	}
	titles := slices.Collect(maps.Values(waiting))
	return "Lost the network" + inSession(titles[0]) + ". Anvil resumes on its own once it's back; esc stops it."
}

// inSession is ` in "title"`, or "" for an untitled session.
func inSession(title string) string {
	if title == "" {
		return ""
	}
	return fmt.Sprintf(" in %q", title)
}

// HandleMsg implements feature.
func (*awayNotices) HandleMsg(tea.Msg) (tea.Cmd, bool) { return nil, false }

// HandleKey implements feature.
func (*awayNotices) HandleKey(tea.KeyPressMsg) (tea.Cmd, bool) { return nil, false }

// HandleAction implements feature.
func (*awayNotices) HandleAction(dialog.Action) (tea.Cmd, bool) { return nil, false }
