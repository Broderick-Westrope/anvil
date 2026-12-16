package remote

// Methods the contract does not carry yet. Each records itself in
// NotCarried and returns zero values, or ErrNotCarried where it can fail.

import (
	"context"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	mcptools "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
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

func (w *Workspace) GetSubagentCall(_ context.Context, _ string) (session.SubagentCall, error) {
	w.missing("GetSubagentCall")
	return session.SubagentCall{}, errNotCarried("GetSubagentCall")
}

func (w *Workspace) AgentTakeReturnedSteers(_ string) []agent.SubagentSteersReturned {
	w.missing("AgentTakeReturnedSteers")
	return nil
}

func (w *Workspace) AgentSubagentQueuedMessages(_ string) []agent.PendingSteer {
	w.missing("AgentSubagentQueuedMessages")
	return nil
}

func (w *Workspace) AgentRemoveSubagentSteer(_ string, _ string) error {
	w.missing("AgentRemoveSubagentSteer")
	return errNotCarried("AgentRemoveSubagentSteer")
}

func (w *Workspace) AgentTakeBackSubagentSteer(_ string, _ string) (string, error) {
	w.missing("AgentTakeBackSubagentSteer")
	return "", errNotCarried("AgentTakeBackSubagentSteer")
}

func (w *Workspace) AnswerLeadQuestion(_ context.Context, _ int64, _ string) (int64, error) {
	w.missing("AnswerLeadQuestion")
	return 0, errNotCarried("AnswerLeadQuestion")
}

func (w *Workspace) ChiefLeads(_ context.Context, _ string) ([]workspace.ChiefLead, error) {
	w.missing("ChiefLeads")
	return nil, errNotCarried("ChiefLeads")
}

func (w *Workspace) MarkLeadViewed(_ context.Context, _ string) error {
	w.missing("MarkLeadViewed")
	return errNotCarried("MarkLeadViewed")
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

func (w *Workspace) AgentBranchSummaryRunning(_ string) bool {
	w.missing("AgentBranchSummaryRunning")
	return false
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

func (w *Workspace) AgentPause(_ context.Context, _ time.Duration) (resume func(), err error) {
	w.missing("AgentPause")
	return func() {}, errNotCarried("AgentPause")
}

func (w *Workspace) UpdateAgentModel(_ context.Context) error {
	w.missing("UpdateAgentModel")
	return errNotCarried("UpdateAgentModel")
}

func (w *Workspace) InitOrchestratorAgent(_ context.Context) error {
	w.missing("InitOrchestratorAgent")
	return errNotCarried("InitOrchestratorAgent")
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

func (w *Workspace) PermissionLastTriage() time.Time {
	w.missing("PermissionLastTriage")
	return time.Time{}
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

func (w *Workspace) UpdatePreferredModel(_ config.Scope, _ config.SelectedModelType, _ config.SelectedModel) error {
	w.missing("UpdatePreferredModel")
	return errNotCarried("UpdatePreferredModel")
}

func (w *Workspace) SetCompactMode(_ config.Scope, _ bool) error {
	w.missing("SetCompactMode")
	return errNotCarried("SetCompactMode")
}

func (w *Workspace) SetTransparentBackground(_ config.Scope, _ bool) error {
	w.missing("SetTransparentBackground")
	return errNotCarried("SetTransparentBackground")
}

func (w *Workspace) SetProviderAPIKey(_ config.Scope, _ string, _ any) error {
	w.missing("SetProviderAPIKey")
	return errNotCarried("SetProviderAPIKey")
}

func (w *Workspace) SetConfigField(_ config.Scope, _ string, _ any) error {
	w.missing("SetConfigField")
	return errNotCarried("SetConfigField")
}

func (w *Workspace) RemoveConfigField(_ config.Scope, _ string) error {
	w.missing("RemoveConfigField")
	return errNotCarried("RemoveConfigField")
}

func (w *Workspace) RefreshOAuthToken(_ context.Context, _ config.Scope, _ string) error {
	w.missing("RefreshOAuthToken")
	return errNotCarried("RefreshOAuthToken")
}

func (w *Workspace) InitializePrompt() (string, error) {
	w.missing("InitializePrompt")
	return "", errNotCarried("InitializePrompt")
}

func (w *Workspace) ReloadConfigAndPlugins(_ context.Context) workspace.ReloadReport {
	w.missing("ReloadConfigAndPlugins")
	return workspace.ReloadReport{}
}

func (w *Workspace) SkillStates() []*skills.SkillState {
	w.missing("SkillStates")
	return nil
}

func (w *Workspace) ActiveSkillByName(_ string) *skills.Skill {
	w.missing("ActiveSkillByName")
	return nil
}

func (w *Workspace) MCPGetStates() map[string]mcptools.ClientInfo {
	w.missing("MCPGetStates")
	return nil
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
