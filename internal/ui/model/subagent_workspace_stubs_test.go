package model

import (
	"context"
	"database/sql"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

// The test workspaces embed workspace.Workspace, so they answer the
// subagent steering calls the drill-in view makes on every render: no
// task call is ever running in them.

func (w *uiTestWorkspace) AgentSubagentRunning(string) bool                        { return false }
func (w *uiTestWorkspace) AgentSubagentQueuedMessages(string) []agent.PendingSteer { return nil }
func (w *uiTestWorkspace) GetSubagentCall(context.Context, string) (session.SubagentCall, error) {
	return session.SubagentCall{}, sql.ErrNoRows
}

func (w *jobsWorkspace) AgentSubagentRunning(string) bool                        { return false }
func (w *jobsWorkspace) AgentSubagentQueuedMessages(string) []agent.PendingSteer { return nil }
func (w *jobsWorkspace) GetSubagentCall(context.Context, string) (session.SubagentCall, error) {
	return session.SubagentCall{}, sql.ErrNoRows
}

func (w *uiTestWorkspace) AgentTakeReturnedSteers(string) []agent.SubagentSteersReturned {
	return nil
}

func (w *jobsWorkspace) AgentTakeReturnedSteers(string) []agent.SubagentSteersReturned { return nil }

func (w *animWorkspace) AgentSubagentRunning(string) bool { return false }

func (w *animWorkspace) GetSubagentCall(context.Context, string) (session.SubagentCall, error) {
	return session.SubagentCall{}, sql.ErrNoRows
}
