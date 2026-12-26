package message

// turnRole is how a message takes part in deciding where turns start.
type turnRole int

const (
	turnRoleOther turnRole = iota
	// turnRoleHuman always starts a turn.
	turnRoleHuman
	// turnRoleInjected joins the run before it when that run is still
	// going, and otherwise starts one.
	turnRoleInjected
	turnRoleAssistant
	turnRoleTool
	turnRoleCompaction
)

func (m *Message) turnRole() turnRole {
	switch m.Role {
	case User:
		switch {
		case m.MessageType == MessageTypeBranchSummary:
			return turnRoleHuman
		case m.MessageType == MessageTypeJobEvent, m.MessageType == MessageTypeSubagentInjection, len(m.Injections()) > 0:
			return turnRoleInjected
		}
		return turnRoleHuman
	case Assistant:
		if m.MessageType == MessageTypeCompaction {
			return turnRoleCompaction
		}
		return turnRoleAssistant
	case Tool:
		return turnRoleTool
	}
	return turnRoleOther
}

// continuesRun reports whether a run is still going after m, so an
// injected message after it joins that run: m is user-role, a tool result,
// or an assistant message that called tools or finished calling them.
func (m *Message) continuesRun() bool {
	switch m.turnRole() {
	case turnRoleHuman, turnRoleInjected, turnRoleTool:
		return true
	case turnRoleAssistant:
		return len(m.ToolCalls()) > 0 || m.FinishReason() == FinishReasonToolUse
	}
	return false
}

// StartsTurn reports whether cur, after prev, starts a turn, by the rule
// the TUI folds turns with: a person's message, a branch summary or a
// compaction always does, and an injected message (a steer, a retry or a
// job event) does when the run before it is over. A zero prev is no
// message, which ends no run.
func StartsTurn(prev, cur Message) bool {
	switch cur.turnRole() {
	case turnRoleHuman, turnRoleCompaction:
		return true
	case turnRoleInjected:
		return !prev.continuesRun()
	}
	return false
}
