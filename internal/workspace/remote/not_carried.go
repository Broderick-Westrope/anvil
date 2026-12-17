package remote

// Methods the contract does not carry yet. Each records itself in
// NotCarried and returns zero values, or ErrNotCarried where it can fail.

import (
	"context"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	mcptools "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func (w *Workspace) AgentIsStepRunning(_ string) bool {
	w.missing("AgentIsStepRunning")
	return false
}

func (w *Workspace) AgentQueuedPromptsTotal() int {
	w.missing("AgentQueuedPromptsTotal")
	return 0
}

func (w *Workspace) AgentQueuedItemsBySession() map[string][]agent.QueuedItem {
	w.missing("AgentQueuedItemsBySession")
	return nil
}

func (w *Workspace) AgentSubagentRunning(_ string) bool {
	w.missing("AgentSubagentRunning")
	return false
}

func (w *Workspace) AgentCallRunning(_ session.SubagentCall) bool {
	w.missing("AgentCallRunning")
	return false
}

func (w *Workspace) AgentRunningBackgroundTasks(_ string) []agent.BackgroundTask {
	w.missing("AgentRunningBackgroundTasks")
	return nil
}

func (w *Workspace) AgentBackgroundRequester(_ string) string {
	w.missing("AgentBackgroundRequester")
	return ""
}

func (w *Workspace) AgentInterruptBackgroundTasks(_ context.Context) (reopen func()) {
	w.missing("AgentInterruptBackgroundTasks")
	return func() {}
}

func (w *Workspace) AgentTakeReturnedSteers(_ string) []agent.SubagentSteersReturned {
	w.missing("AgentTakeReturnedSteers")
	return nil
}

func (w *Workspace) AgentSubagentQueuedMessages(_ string) []agent.PendingSteer {
	w.missing("AgentSubagentQueuedMessages")
	return nil
}

func (w *Workspace) AgentBranchSummaryRunning(_ string) bool {
	w.missing("AgentBranchSummaryRunning")
	return false
}

func (w *Workspace) AgentPause(_ context.Context, _ time.Duration) (resume func(), err error) {
	w.missing("AgentPause")
	return func() {}, errNotCarried("AgentPause")
}

func (w *Workspace) LSPGetStates() map[string]workspace.LSPClientInfo {
	w.missing("LSPGetStates")
	return nil
}

func (w *Workspace) LSPGetDiagnosticCounts(_ string) lsp.DiagnosticCounts {
	w.missing("LSPGetDiagnosticCounts")
	return lsp.DiagnosticCounts{}
}

func (w *Workspace) ListSessionJobs(_ string) []shell.JobInfo {
	w.missing("ListSessionJobs")
	return nil
}

func (w *Workspace) RunningJobs() []shell.JobInfo {
	w.missing("RunningJobs")
	return nil
}

func (w *Workspace) MCPGetStates() map[string]mcptools.ClientInfo {
	w.missing("MCPGetStates")
	return nil
}
