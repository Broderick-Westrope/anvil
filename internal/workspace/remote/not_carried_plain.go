package remote

// Methods the contract does not carry yet. Each records itself in
// NotCarried and returns zero values, or ErrNotCarried where it can fail.

import (
	"context"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func (w *Workspace) SaveSession(_ context.Context, _ session.Session) (session.Session, error) {
	w.missing("SaveSession")
	return session.Session{}, errNotCarried("SaveSession")
}

func (w *Workspace) RenameSession(_ context.Context, _ string, _ string, _ bool) error {
	w.missing("RenameSession")
	return errNotCarried("RenameSession")
}

func (w *Workspace) SetSessionPin(_ context.Context, _ string, _ bool, _ string) error {
	w.missing("SetSessionPin")
	return errNotCarried("SetSessionPin")
}

func (w *Workspace) DeleteSession(_ context.Context, _ string) error {
	w.missing("DeleteSession")
	return errNotCarried("DeleteSession")
}

func (w *Workspace) ListUserMessages(_ context.Context, _ string) ([]message.Message, error) {
	w.missing("ListUserMessages")
	return nil, errNotCarried("ListUserMessages")
}

func (w *Workspace) ListUserMessagesByWorkingDir(_ context.Context, _ string) ([]message.Message, error) {
	w.missing("ListUserMessagesByWorkingDir")
	return nil, errNotCarried("ListUserMessagesByWorkingDir")
}

func (w *Workspace) GetBranchPath(_ context.Context, _ string) ([]message.Message, error) {
	w.missing("GetBranchPath")
	return nil, errNotCarried("GetBranchPath")
}

func (w *Workspace) GetAllSessionMessages(_ context.Context, _ string) ([]message.Message, error) {
	w.missing("GetAllSessionMessages")
	return nil, errNotCarried("GetAllSessionMessages")
}

func (w *Workspace) MoveLeaf(_ context.Context, _ string, _ string) error {
	w.missing("MoveLeaf")
	return errNotCarried("MoveLeaf")
}

func (w *Workspace) WriteMetadataEntry(_ context.Context, _ string, _ message.CreateMessageParams) error {
	w.missing("WriteMetadataEntry")
	return errNotCarried("WriteMetadataEntry")
}

func (w *Workspace) AgentEditQueued(_ string, _ string) (agent.QueuedInput, error) {
	w.missing("AgentEditQueued")
	return agent.QueuedInput{}, errNotCarried("AgentEditQueued")
}

func (w *Workspace) AgentEndQueueEdit(_ string) {
	w.missing("AgentEndQueueEdit")
}

func (w *Workspace) AgentSetQueueDialogOpen(_ string, _ bool) {
	w.missing("AgentSetQueueDialogOpen")
}

func (w *Workspace) AgentSteerSubagent(_ string, _ string, _ bool) error {
	w.missing("AgentSteerSubagent")
	return errNotCarried("AgentSteerSubagent")
}

func (w *Workspace) AgentCancelSubagent(_ string) bool {
	w.missing("AgentCancelSubagent")
	return false
}

func (w *Workspace) GetSubagentCall(_ context.Context, _ string) (session.SubagentCall, error) {
	w.missing("GetSubagentCall")
	return session.SubagentCall{}, errNotCarried("GetSubagentCall")
}

func (w *Workspace) AgentRemoveSubagentSteer(_ string, _ string) error {
	w.missing("AgentRemoveSubagentSteer")
	return errNotCarried("AgentRemoveSubagentSteer")
}

func (w *Workspace) AgentTakeBackSubagentSteer(_ string, _ string) (string, error) {
	w.missing("AgentTakeBackSubagentSteer")
	return "", errNotCarried("AgentTakeBackSubagentSteer")
}

func (w *Workspace) AgentSummarize(_ context.Context, _ string) error {
	w.missing("AgentSummarize")
	return errNotCarried("AgentSummarize")
}

func (w *Workspace) AgentStartBranchSummary(_ agent.BranchSummaryRequest) (string, error) {
	w.missing("AgentStartBranchSummary")
	return "", errNotCarried("AgentStartBranchSummary")
}

func (w *Workspace) AgentCancelBranchSummary(_ string) {
	w.missing("AgentCancelBranchSummary")
}

func (w *Workspace) AgentDiscardBranchSummary(_ context.Context, _ string, _ string) error {
	w.missing("AgentDiscardBranchSummary")
	return errNotCarried("AgentDiscardBranchSummary")
}

func (w *Workspace) AgentBranchSummarizers() []string {
	w.missing("AgentBranchSummarizers")
	return nil
}

func (w *Workspace) AgentCarryResults(_ context.Context, _ string) (string, error) {
	w.missing("AgentCarryResults")
	return "", errNotCarried("AgentCarryResults")
}

func (w *Workspace) AgentBranchWorthSummarizing(_ context.Context, _ string, _ string) (bool, error) {
	w.missing("AgentBranchWorthSummarizing")
	return false, errNotCarried("AgentBranchWorthSummarizing")
}

func (w *Workspace) AgentRegenerateTitle(_ context.Context, _ string) error {
	w.missing("AgentRegenerateTitle")
	return errNotCarried("AgentRegenerateTitle")
}

func (w *Workspace) GetDefaultSmallModel(_ string) config.SelectedModel {
	w.missing("GetDefaultSmallModel")
	return config.SelectedModel{}
}

func (w *Workspace) PermissionGrantSession(_ string, _ string, _ string, _ config.PermissionAction) error {
	w.missing("PermissionGrantSession")
	return errNotCarried("PermissionGrantSession")
}

func (w *Workspace) PermissionGrantForever(_ string, _ string, _ config.PermissionAction, _ config.Scope) error {
	w.missing("PermissionGrantForever")
	return errNotCarried("PermissionGrantForever")
}

func (w *Workspace) PermissionUnresolvedCount(_ context.Context, _ time.Time) (int, error) {
	w.missing("PermissionUnresolvedCount")
	return 0, errNotCarried("PermissionUnresolvedCount")
}

func (w *Workspace) FileTrackerRecordRead(_ context.Context, _ string, _ string) {
	w.missing("FileTrackerRecordRead")
}

func (w *Workspace) FileTrackerLastReadTime(_ context.Context, _ string, _ string) time.Time {
	w.missing("FileTrackerLastReadTime")
	return time.Time{}
}

func (w *Workspace) FileTrackerListReadFiles(_ context.Context, _ string) ([]string, error) {
	w.missing("FileTrackerListReadFiles")
	return nil, errNotCarried("FileTrackerListReadFiles")
}

func (w *Workspace) LSPStart(_ context.Context, _ string) {
	w.missing("LSPStart")
}

func (w *Workspace) LSPStopAll(_ context.Context) {
	w.missing("LSPStopAll")
}

func (w *Workspace) InitializePrompt() (string, error) {
	w.missing("InitializePrompt")
	return "", errNotCarried("InitializePrompt")
}

func (w *Workspace) MCPRefreshPrompts(_ context.Context, _ string) {
	w.missing("MCPRefreshPrompts")
}

func (w *Workspace) MCPRefreshResources(_ context.Context, _ string) {
	w.missing("MCPRefreshResources")
}

func (w *Workspace) RefreshMCPTools(_ context.Context, _ string) {
	w.missing("RefreshMCPTools")
}

func (w *Workspace) MCPRoutes() ([]agenttools.MCPRouteInfo, bool) {
	w.missing("MCPRoutes")
	return nil, false
}

func (w *Workspace) ReadMCPResource(_ context.Context, _ string, _ string) ([]workspace.MCPResourceContents, error) {
	w.missing("ReadMCPResource")
	return nil, errNotCarried("ReadMCPResource")
}

func (w *Workspace) GetMCPPrompt(_ string, _ string, _ map[string]string) (string, error) {
	w.missing("GetMCPPrompt")
	return "", errNotCarried("GetMCPPrompt")
}

func (w *Workspace) EnableDockerMCP(_ context.Context) error {
	w.missing("EnableDockerMCP")
	return errNotCarried("EnableDockerMCP")
}

func (w *Workspace) DisableDockerMCP() error {
	w.missing("DisableDockerMCP")
	return errNotCarried("DisableDockerMCP")
}

func (w *Workspace) EnableMCP(_ context.Context, _ string) error {
	w.missing("EnableMCP")
	return errNotCarried("EnableMCP")
}

func (w *Workspace) DisableMCP(_ string) error {
	w.missing("DisableMCP")
	return errNotCarried("DisableMCP")
}

func (w *Workspace) MCPAuthenticate(_ context.Context, _ string, _ func(string) error, _ func(mcpauth.Stage, string)) error {
	w.missing("MCPAuthenticate")
	return errNotCarried("MCPAuthenticate")
}
