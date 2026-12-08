package model

import (
	"errors"
	"slices"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
)

// ownSteerIDs lists the IDs of the user's own queued messages, the ones he
// can take back, oldest first.
func ownSteerIDs(queued []agent.PendingSteer) []string {
	var ids []string
	for _, q := range queued {
		if q.From == agent.SteerFromUser {
			ids = append(ids, q.ID)
		}
	}
	return ids
}

// selectNewest selects the newest of the user's queued messages, and
// reports false when there's none.
func (f *subagentSteer) selectNewest(child string) bool {
	ids := ownSteerIDs(f.ws.AgentSubagentQueuedMessages(child))
	if len(ids) == 0 {
		return false
	}
	f.selected = ids[len(ids)-1]
	return true
}

// queueKey handles a key while a queued message is selected. It reports
// false, having deselected the row, for a key meant for the input.
func (f *subagentSteer) queueKey(child string, msg tea.KeyPressMsg) (tea.Cmd, bool) {
	ids := ownSteerIDs(f.ws.AgentSubagentQueuedMessages(child))
	i := slices.Index(ids, f.selected)
	if i < 0 {
		// Delivered since it was selected.
		f.selected = ""
		return nil, key.Matches(msg, f.keys.Up, f.keys.Down, f.keys.Remove, f.keys.Send)
	}
	switch {
	case key.Matches(msg, f.keys.Up):
		f.selected = ids[max(0, i-1)]
	case key.Matches(msg, f.keys.Down) && i == len(ids)-1:
		f.selected = ""
	case key.Matches(msg, f.keys.Down):
		f.selected = ids[i+1]
	case key.Matches(msg, f.keys.Remove):
		f.selected = ""
		if err := f.ws.AgentRemoveSubagentSteer(child, ids[i]); err != nil {
			return steerQueueError("removed", err), true
		}
	case key.Matches(msg, f.keys.Send):
		return f.takeBack(child, ids[i]), true
	default:
		f.selected = ""
		return nil, false
	}
	return nil, true
}

// takeBack moves the queued message id back into the input, which is
// empty while a row is selected; re-sent, it goes to the end of the queue.
func (f *subagentSteer) takeBack(child, id string) tea.Cmd {
	f.selected = ""
	text, err := f.ws.AgentTakeBackSubagentSteer(child, id)
	if err != nil {
		return steerQueueError("taken back", err)
	}
	f.input.SetValue(text)
	return nil
}

func steerQueueError(what string, err error) tea.Cmd {
	if errors.Is(err, agent.ErrSteerDelivered) {
		return util.ReportWarn("Not " + what + ": the subagent already has it (already delivered)")
	}
	return util.ReportWarn("Not " + what + ": " + err.Error())
}
