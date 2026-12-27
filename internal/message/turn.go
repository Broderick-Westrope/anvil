package message

type turnRole int

const (
	turnRoleOther turnRole = iota
	turnRoleHuman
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

func (m *Message) continuesRun() bool {
	switch m.turnRole() {
	case turnRoleHuman, turnRoleInjected, turnRoleTool:
		return true
	case turnRoleAssistant:
		return len(m.ToolCalls()) > 0 || m.FinishReason() == FinishReasonToolUse
	}
	return false
}

func StartsTurn(prev, cur Message) bool {
	switch cur.turnRole() {
	case turnRoleHuman, turnRoleCompaction:
		return true
	case turnRoleInjected:
		return !prev.continuesRun()
	}
	return false
}
