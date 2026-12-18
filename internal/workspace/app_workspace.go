package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	mcptools "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/lsp"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/Broderick-Westrope/anvil/internal/skills"
)

// AppWorkspace implements the Workspace interface by delegating
// directly to an in-process [app.App] instance. This is the default
// mode when the client/server architecture is not enabled.
type AppWorkspace struct {
	app      *app.App
	store    *config.ConfigStore
	ancestry *sessionAncestry

	// reloadMu serialises ReloadConfigAndPlugins.
	reloadMu sync.Mutex
}

// NewAppWorkspace creates a new AppWorkspace wrapping the given app
// and config store.
func NewAppWorkspace(a *app.App, store *config.ConfigStore) *AppWorkspace {
	w := &AppWorkspace{
		app:   a,
		store: store,
	}
	w.ancestry = newSessionAncestry(func(ctx context.Context, sessionID string) (string, error) {
		s, err := a.Sessions.Get(ctx, sessionID)
		if err != nil {
			return "", err
		}
		return s.ParentSessionID, nil
	})
	return w
}

// ErrChiefWindowSessions refuses a new session in the chief window, which
// runs only the chief session.
var ErrChiefWindowSessions = errors.New("the chief window (anvil --chief) runs only the chief session; start other sessions in another window")

// ChiefSessionID returns the chief session when this process holds the
// chief lease, or "".
func (w *AppWorkspace) ChiefSessionID() string {
	if w.store == nil {
		return ""
	}
	return w.store.ChiefSessionID()
}

// refuseChiefWrite keeps every window but the chief's from writing to the
// chief session, which may be opened anywhere to read.
func (w *AppWorkspace) refuseChiefWrite(ctx context.Context, sessionID string) error {
	return session.RefuseChiefWrite(ctx, w.app.Sessions, w.ChiefSessionID() != "", sessionID)
}

// -- Sessions --

func (w *AppWorkspace) CreateSession(ctx context.Context, title string) (session.Session, error) {
	if w.ChiefSessionID() != "" {
		return session.Session{}, ErrChiefWindowSessions
	}
	workingDir := w.WorkingDir()
	resolved, err := filepath.EvalSymlinks(workingDir)
	if err == nil {
		workingDir = resolved
	}
	return w.app.Sessions.Create(ctx, title, workingDir)
}

func (w *AppWorkspace) GetSession(ctx context.Context, sessionID string) (session.Session, error) {
	return w.app.Sessions.Get(ctx, sessionID)
}

func (w *AppWorkspace) ListSessions(ctx context.Context, workingDir string) ([]session.Session, error) {
	return w.app.Sessions.List(ctx, workingDir)
}

func (w *AppWorkspace) SaveSession(ctx context.Context, sess session.Session) (session.Session, error) {
	if err := w.refuseChiefWrite(ctx, sess.ID); err != nil {
		return session.Session{}, err
	}
	return w.app.Sessions.Save(ctx, sess)
}

func (w *AppWorkspace) RenameSession(ctx context.Context, sessionID string, title string, titleIsCustom bool) error {
	if err := w.refuseChiefWrite(ctx, sessionID); err != nil {
		return err
	}
	return w.app.Sessions.Rename(ctx, sessionID, title, titleIsCustom)
}

func (w *AppWorkspace) SetSessionPin(ctx context.Context, sessionID string, pinned bool, note string) error {
	if err := w.refuseChiefWrite(ctx, sessionID); err != nil {
		return err
	}
	return w.app.Sessions.SetPin(ctx, sessionID, pinned, note)
}

// DeleteSession deletes the session with its messages and jobs. Its child
// sessions are left in place.
func (w *AppWorkspace) DeleteSession(ctx context.Context, sessionID string) error {
	if err := w.app.Sessions.Delete(ctx, sessionID); err != nil {
		return err
	}
	// Its queued prompts can no longer be reached, run or cleared.
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.ForgetSession(sessionID)
	}
	return nil
}

func (w *AppWorkspace) CreateAgentToolSessionID(messageID, toolCallID string) string {
	return w.app.Sessions.CreateAgentToolSessionID(messageID, toolCallID)
}

func (w *AppWorkspace) ParseAgentToolSessionID(sessionID string) (string, string, bool) {
	return w.app.Sessions.ParseAgentToolSessionID(sessionID)
}

// -- Messages --

func (w *AppWorkspace) ListMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	// Drain any debounced updates so the caller observes the latest
	// in-memory state. message.Service buffers streaming deltas and a
	// cold List would otherwise miss them at session-switch time.
	if err := w.app.Messages.FlushAll(ctx); err != nil {
		return nil, err
	}
	return w.app.Messages.List(ctx, sessionID)
}

func (w *AppWorkspace) ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.app.Messages.ListUserMessages(ctx, sessionID)
}

func (w *AppWorkspace) ListUserMessagesByWorkingDir(ctx context.Context, workingDir string) ([]message.Message, error) {
	return w.app.Messages.ListUserMessagesByWorkingDir(ctx, workingDir)
}

func (w *AppWorkspace) GetBranchPath(ctx context.Context, leafMessageID string) ([]message.Message, error) {
	return w.app.Messages.GetBranchPath(ctx, leafMessageID)
}

func (w *AppWorkspace) GetAllSessionMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.app.Messages.GetAllSessionMessages(ctx, sessionID)
}

func (w *AppWorkspace) MoveLeaf(ctx context.Context, sessionID, leafMessageID string) error {
	if err := w.refuseChiefWrite(ctx, sessionID); err != nil {
		return err
	}
	return w.app.Sessions.MoveLeaf(ctx, sessionID, leafMessageID)
}

// WriteMetadataEntry creates a metadata message under the session's
// current leaf, read in the same transaction, and advances the leaf to it.
// It's written through the session's queue, after work in flight, so it
// can't land beside something written meanwhile (a turn) on a side
// branch. params' ParentMessageID must be empty; it's decided here.
func (w *AppWorkspace) WriteMetadataEntry(ctx context.Context, sessionID string, params message.CreateMessageParams) error {
	if params.ParentMessageID != "" {
		return errors.New("metadata entries go on the session's current leaf; leave ParentMessageID empty")
	}
	if err := w.refuseChiefWrite(ctx, sessionID); err != nil {
		return err
	}
	write := func(ctx context.Context) error {
		_, err := w.app.Messages.AppendToLeaf(ctx, sessionID, params)
		return err
	}
	if w.app.AgentCoordinator == nil {
		return write(ctx)
	}
	return w.app.AgentCoordinator.RunInSession(ctx, sessionID, write)
}

// -- Agent --

func (w *AppWorkspace) AgentRun(ctx context.Context, sessionID, prompt string, input agent.QueuedInput) error {
	if w.app.AgentCoordinator == nil {
		return errors.New("agent coordinator not initialized")
	}
	_, err := w.app.AgentCoordinator.RunInput(ctx, sessionID, prompt, input)
	return err
}

func (w *AppWorkspace) AgentCancel(sessionID string) {
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.Cancel(sessionID)
	}
}

func (w *AppWorkspace) AgentIsBusy() bool {
	if w.app.AgentCoordinator == nil {
		return false
	}
	return w.app.AgentCoordinator.IsBusy()
}

func (w *AppWorkspace) AgentPause(ctx context.Context, budget time.Duration) (func(), error) {
	if w.app.AgentCoordinator == nil {
		return func() {}, nil
	}
	return w.app.AgentCoordinator.Pause(ctx, budget)
}

func (w *AppWorkspace) AgentIsSessionBusy(sessionID string) bool {
	if w.app.AgentCoordinator == nil {
		return false
	}
	return w.app.AgentCoordinator.IsSessionBusy(sessionID)
}

func (w *AppWorkspace) AgentIsStepRunning(assistantMessageID string) bool {
	if w.app.AgentCoordinator == nil {
		return false
	}
	return w.app.AgentCoordinator.IsStepRunning(assistantMessageID)
}

func (w *AppWorkspace) AgentModel() AgentModel {
	if w.app.AgentCoordinator == nil {
		return AgentModel{}
	}
	m := w.app.AgentCoordinator.Model()
	return AgentModel{
		CatwalkCfg: m.CatwalkCfg,
		ModelCfg:   m.ModelCfg,
	}
}

func (w *AppWorkspace) AgentIsReady() bool {
	return w.app.AgentCoordinator != nil
}

func (w *AppWorkspace) AgentQueuedPrompts(sessionID string) int {
	if w.app.AgentCoordinator == nil {
		return 0
	}
	return w.app.AgentCoordinator.QueuedPrompts(sessionID)
}

func (w *AppWorkspace) AgentQueuedItems(sessionID string) []agent.QueuedItem {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.QueuedItems(sessionID)
}

func (w *AppWorkspace) AgentQueuedItemsBySession() map[string][]agent.QueuedItem {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.QueuedItemsBySession()
}

func (w *AppWorkspace) AgentQueuedPromptsTotal() int {
	if w.app.AgentCoordinator == nil {
		return 0
	}
	return w.app.AgentCoordinator.QueuedPromptsTotal()
}

func (w *AppWorkspace) AgentRemoveQueued(sessionID, itemID string) (agent.QueuedInput, error) {
	if w.app.AgentCoordinator == nil {
		return agent.QueuedInput{}, agent.ErrNotQueued
	}
	return w.app.AgentCoordinator.RemoveQueued(sessionID, itemID)
}

func (w *AppWorkspace) AgentEditQueued(sessionID, itemID string) (agent.QueuedInput, error) {
	if w.app.AgentCoordinator == nil {
		return agent.QueuedInput{}, agent.ErrNotQueued
	}
	return w.app.AgentCoordinator.EditQueued(sessionID, itemID)
}

func (w *AppWorkspace) AgentMoveQueued(sessionID, itemID string, delta int) error {
	if w.app.AgentCoordinator == nil {
		return agent.ErrNotQueued
	}
	return w.app.AgentCoordinator.MoveQueued(sessionID, itemID, delta)
}

func (w *AppWorkspace) AgentSetQueuePaused(sessionID string, paused bool) {
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.SetQueuePaused(sessionID, paused)
	}
}

func (w *AppWorkspace) AgentQueuePaused(sessionID string) bool {
	return w.app.AgentCoordinator != nil && w.app.AgentCoordinator.QueuePaused(sessionID)
}

func (w *AppWorkspace) AgentEndQueueEdit(sessionID string) {
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.EndQueueEdit(sessionID)
	}
}

func (w *AppWorkspace) AgentSetQueueDialogOpen(sessionID string, open bool) {
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.SetQueueDialogOpen(sessionID, open)
	}
}

func (w *AppWorkspace) AgentSteerSubagent(childSessionID, text string, interrupt bool) error {
	if w.app.AgentCoordinator == nil {
		return errors.New("agent coordinator not initialized")
	}
	return w.app.AgentCoordinator.SteerSubagent(childSessionID, text, interrupt)
}

func (w *AppWorkspace) AgentCancelSubagent(childSessionID string) bool {
	if w.app.AgentCoordinator == nil {
		return false
	}
	return w.app.AgentCoordinator.CancelSubagent(childSessionID)
}

func (w *AppWorkspace) AgentSubagentRunning(childSessionID string) bool {
	if w.app.AgentCoordinator == nil {
		return false
	}
	return w.app.AgentCoordinator.SubagentRunning(childSessionID)
}

func (w *AppWorkspace) AgentRunningBackgroundTasks(parentSessionID string) []agent.BackgroundTask {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.RunningBackgroundTasks(parentSessionID)
}

func (w *AppWorkspace) AgentBackgroundRequester(sessionID string) string {
	if w.app.AgentCoordinator == nil {
		return ""
	}
	return w.app.AgentCoordinator.BackgroundRequester(sessionID)
}

func (w *AppWorkspace) AgentInterruptBackgroundTasks(ctx context.Context) (reopen func()) {
	if w.app.AgentCoordinator == nil {
		return func() {}
	}
	return w.app.AgentCoordinator.InterruptBackgroundTasks(ctx)
}

func (w *AppWorkspace) GetSubagentCall(ctx context.Context, callID string) (session.SubagentCall, error) {
	return w.app.Sessions.GetSubagentCall(ctx, callID)
}

func (w *AppWorkspace) AgentTakeReturnedSteers(rootSessionID string) []agent.SubagentSteersReturned {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.TakeReturnedSteers(rootSessionID)
}

func (w *AppWorkspace) AgentClearQueue(sessionID string) {
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.ClearQueue(sessionID)
	}
}

func (w *AppWorkspace) AgentSummarize(ctx context.Context, sessionID string) error {
	if w.app.AgentCoordinator == nil {
		return errors.New("agent coordinator not initialized")
	}
	return w.app.AgentCoordinator.Summarize(ctx, sessionID)
}

func (w *AppWorkspace) AgentCarryResults(ctx context.Context, sessionID string) (string, error) {
	if w.app.AgentCoordinator == nil {
		// Without an agent nothing ran in the background to carry.
		return "", nil
	}
	return w.app.AgentCoordinator.CarryResults(ctx, sessionID)
}

func (w *AppWorkspace) AgentBranchWorthSummarizing(ctx context.Context, fromLeaf, target string) (bool, error) {
	if w.app.AgentCoordinator == nil {
		return false, errors.New("agent coordinator not initialized")
	}
	return w.app.AgentCoordinator.BranchWorthSummarizing(ctx, fromLeaf, target)
}

func (w *AppWorkspace) AgentStartBranchSummary(req agent.BranchSummaryRequest) (string, error) {
	if err := w.refuseChiefWrite(context.Background(), req.SessionID); err != nil {
		return "", err
	}
	return w.app.BranchSummaries.Start(req)
}

func (w *AppWorkspace) AgentCancelBranchSummary(sessionID string) {
	w.app.BranchSummaries.Cancel(sessionID)
}

func (w *AppWorkspace) AgentBranchSummaryRunning(sessionID string) bool {
	return w.app.BranchSummaries.Running(sessionID)
}

func (w *AppWorkspace) AgentDiscardBranchSummary(ctx context.Context, sessionID, summaryID string) error {
	if err := w.refuseChiefWrite(ctx, sessionID); err != nil {
		return err
	}
	if w.app.AgentCoordinator == nil {
		return errors.New("agent coordinator not initialized")
	}
	return w.app.AgentCoordinator.DiscardBranchSummary(ctx, sessionID, summaryID)
}

func (w *AppWorkspace) AgentBranchSummarizers() []string {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.BranchSummarizers()
}

func (w *AppWorkspace) AgentRegenerateTitle(ctx context.Context, sessionID string) error {
	if err := w.refuseChiefWrite(ctx, sessionID); err != nil {
		return err
	}
	if w.app.AgentCoordinator == nil {
		return errors.New("agent coordinator not initialized")
	}
	return w.app.AgentCoordinator.RegenerateTitle(ctx, sessionID)
}

func (w *AppWorkspace) UpdateAgentModel(ctx context.Context) error {
	return w.app.UpdateAgentModel(ctx)
}

func (w *AppWorkspace) InitOrchestratorAgent(ctx context.Context) error {
	return w.app.InitOrchestratorAgent(ctx)
}

func (w *AppWorkspace) SetComposerState(sessionID string, open, hasDraft, navigating bool) {
	w.app.SetComposerState(sessionID, open, hasDraft, navigating)
}

func (w *AppWorkspace) GetDefaultSmallModel(providerID string) config.SelectedModel {
	return w.app.GetDefaultSmallModel(providerID)
}

// -- Permissions --

func (w *AppWorkspace) PermissionGrant(perm permission.PermissionRequest) {
	w.app.Permissions.Grant(perm)
}

func (w *AppWorkspace) PermissionGrantSession(sessionID, toolPattern, inputPattern string, action config.PermissionAction) error {
	return w.app.Permissions.GrantSession(sessionID, toolPattern, inputPattern, action)
}

func (w *AppWorkspace) PermissionGrantForever(toolPattern, inputPattern string, action config.PermissionAction, scope config.Scope) error {
	return w.app.Permissions.GrantForever(toolPattern, inputPattern, action, scope)
}

func (w *AppWorkspace) PermissionDeny(perm permission.PermissionRequest, reason string) {
	w.app.Permissions.Deny(perm, reason)
}

func (w *AppWorkspace) PermissionPending() (permission.PendingPermission, bool) {
	return w.app.Permissions.PendingRequest()
}

// PermissionsPending returns every prompt waiting for a person, oldest
// first.
func (w *AppWorkspace) PermissionsPending() []permission.PendingPermission {
	if l, ok := w.app.Permissions.(permission.PendingLister); ok {
		return l.PendingRequests()
	}
	if p, ok := w.PermissionPending(); ok {
		return []permission.PendingPermission{p}
	}
	return nil
}

func (w *AppWorkspace) PermissionYoloLevel() config.YoloLevel {
	return w.app.Permissions.YoloLevel()
}

func (w *AppWorkspace) PermissionSetYoloLevel(level config.YoloLevel) {
	w.app.Permissions.SetYoloLevel(level)
}

func (w *AppWorkspace) PermissionBouncerConfigured() bool {
	return w.app.Permissions.BouncerConfigured()
}

func (w *AppWorkspace) PermissionBouncerMode() permission.BouncerMode {
	return w.app.Permissions.BouncerMode()
}

func (w *AppWorkspace) PermissionSetBouncerMode(mode permission.BouncerMode) {
	w.app.Permissions.SetBouncerMode(mode)
}

func (w *AppWorkspace) PermissionUnresolvedCount(ctx context.Context, since time.Time) (int, error) {
	return w.app.PermissionUnresolvedCount(ctx, since)
}

func (w *AppWorkspace) PermissionLastTriage() time.Time {
	return w.store.LastPermissionTriage()
}

// -- FileTracker --

func (w *AppWorkspace) FileTrackerRecordRead(ctx context.Context, sessionID, path string) {
	w.app.FileTracker.RecordRead(ctx, sessionID, path)
}

func (w *AppWorkspace) FileTrackerLastReadTime(ctx context.Context, sessionID, path string) time.Time {
	return w.app.FileTracker.LastReadTime(ctx, sessionID, path)
}

func (w *AppWorkspace) FileTrackerListReadFiles(ctx context.Context, sessionID string) ([]string, error) {
	return w.app.FileTracker.ListReadFiles(ctx, sessionID)
}

// -- LSP --

func (w *AppWorkspace) LSPStart(ctx context.Context, path string) {
	w.app.LSPManager.Start(ctx, path)
}

func (w *AppWorkspace) LSPStopAll(ctx context.Context) {
	w.app.LSPManager.StopAll(ctx)
}

func (w *AppWorkspace) LSPGetStates() map[string]LSPClientInfo {
	states := app.GetLSPStates()
	result := make(map[string]LSPClientInfo, len(states))
	for k, v := range states {
		result[k] = LSPClientInfo{
			Name:            v.Name,
			State:           v.State,
			Error:           v.Error,
			DiagnosticCount: v.DiagnosticCount,
			ConnectedAt:     v.ConnectedAt,
		}
	}
	return result
}

func (w *AppWorkspace) LSPGetDiagnosticCounts(name string) lsp.DiagnosticCounts {
	state, ok := app.GetLSPState(name)
	if !ok || state.Client == nil {
		return lsp.DiagnosticCounts{}
	}
	return state.Client.GetDiagnosticCounts()
}

// -- Jobs --

func (w *AppWorkspace) ListSessionJobs(sessionID string) []shell.JobInfo {
	return w.ancestry.filterSessionTreeJobs(context.Background(), shell.GetBackgroundShellManager().ListAll(), sessionID)
}

// SessionAncestors returns sessionID's ancestor sessions, nearest first,
// so a client holding jobs can filter them by session tree.
func (w *AppWorkspace) SessionAncestors(ctx context.Context, sessionID string) []string {
	return w.ancestry.ancestors(ctx, sessionID)
}

func (w *AppWorkspace) RunningJobs() []shell.JobInfo {
	if w.app == nil || w.app.AgentCoordinator == nil {
		return nil
	}
	var running []shell.JobInfo
	for _, job := range shell.GetBackgroundShellManager().ListAll() {
		if !job.Done {
			running = append(running, job)
		}
	}
	return running
}

// -- Config (read-only) --

func (w *AppWorkspace) Config() *config.Config {
	return w.store.Config()
}

func (w *AppWorkspace) DiagramsEnabled() bool {
	return w.store.DiagramsEnabled()
}

func (w *AppWorkspace) WorkingDir() string {
	return w.store.WorkingDir()
}

func (w *AppWorkspace) Resolver() config.VariableResolver {
	return w.store.Resolver()
}

// -- Config mutations --

func (w *AppWorkspace) UpdatePreferredModel(scope config.Scope, modelType config.SelectedModelType, model config.SelectedModel) error {
	return w.store.UpdatePreferredModel(scope, modelType, model)
}

func (w *AppWorkspace) SetCompactMode(scope config.Scope, enabled bool) error {
	return w.store.SetCompactMode(scope, enabled)
}

func (w *AppWorkspace) SetTransparentBackground(scope config.Scope, enabled bool) error {
	return w.store.SetTransparentBackground(scope, enabled)
}

func (w *AppWorkspace) SetProviderAPIKey(scope config.Scope, providerID string, apiKey any) error {
	if err := w.store.SetProviderAPIKey(scope, providerID, apiKey); err != nil {
		return err
	}
	w.store.SignalAuthComplete(providerID)
	return nil
}

func (w *AppWorkspace) SetConfigField(scope config.Scope, key string, value any) error {
	return w.store.SetConfigField(scope, key, value)
}

func (w *AppWorkspace) RemoveConfigField(scope config.Scope, key string) error {
	return w.store.RemoveConfigField(scope, key)
}

func (w *AppWorkspace) RefreshOAuthToken(ctx context.Context, scope config.Scope, providerID string) error {
	return w.store.RefreshOAuthToken(ctx, scope, providerID)
}

func (w *AppWorkspace) TestProviderAPIKey(provider catwalk.Provider, apiKey string) error {
	pc := config.ProviderConfig{
		ID:      string(provider.ID),
		Name:    provider.Name,
		APIKey:  apiKey,
		Type:    provider.Type,
		BaseURL: provider.APIEndpoint,
	}
	return pc.TestConnection(w.store.Resolver())
}

// -- Project lifecycle --

func (w *AppWorkspace) InitializePrompt() (string, error) {
	return agent.InitializePrompt(w.store)
}

// -- Reload --

// pluginPauseBudget bounds how long a reload waits for running turns before
// it skips the plugin rebuild.
const pluginPauseBudget = 2 * time.Second

// ReloadConfigAndPlugins re-reads config from disk and applies it, then
// rebuilds plugins under a coordinator pause. Calls are serialised so a
// second reload sees the first's result.
func (w *AppWorkspace) ReloadConfigAndPlugins(ctx context.Context) ReloadReport {
	w.reloadMu.Lock()
	defer w.reloadMu.Unlock()

	var r ReloadReport
	if err := w.store.ReloadFromDisk(ctx); err != nil {
		r.ConfigErr = err
	} else {
		// Apply the latest published config rather than the reload's own
		// result: an autoReload may have published a newer one since.
		r.ApplyErr = w.app.ApplyConfig(w.store.Config(), w.store.TrustedBouncer())
	}

	if w.app.AgentCoordinator == nil {
		r.PluginsSkipped = true
	} else if resume, err := w.app.AgentCoordinator.Pause(ctx, pluginPauseBudget); err != nil {
		r.PluginsBusy = true
	} else {
		r.PluginWarnings, r.PluginsErr = w.app.AgentCoordinator.ReloadPlugins(ctx)
		resume()
	}

	startCfg, startB, startRaw := w.store.StartupSnapshot()
	r.RestartRequired = config.RestartRequired(
		startCfg, w.store.Config(),
		startB, w.store.TrustedBouncer(),
		startRaw, w.store.RawProjectDirectory(),
	)
	return r
}

// -- Commands --

func (w *AppWorkspace) CustomCommands() ([]commands.CustomCommand, error) {
	return commands.LoadAllCommands(w.store.Config(), nil)
}

func (w *AppWorkspace) MCPPromptCommands() []commands.MCPPrompt {
	return mcptools.PromptCommands()
}

// -- Skills --

// Skills returns the coordinator's skill states, or the last discovery's
// before the coordinator exists, with the active skills among them.
func (w *AppWorkspace) Skills() SkillCatalog {
	c := SkillCatalog{Builtin: skills.DiscoverBuiltin()}
	if w.app.AgentCoordinator == nil {
		c.States = skills.GetLatestStates()
		return c
	}
	c.States = w.app.AgentCoordinator.SkillStates()
	for _, ss := range c.States {
		if ss.State != skills.StateNormal {
			continue
		}
		if skill := w.app.AgentCoordinator.ActiveSkillByName(ss.Name); skill != nil {
			c.Active = append(c.Active, skill)
		}
	}
	return c
}

// ActiveSkillByName returns the active skill with the given name, or nil if
// not found.
func (w *AppWorkspace) ActiveSkillByName(name string) *skills.Skill {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	return w.app.AgentCoordinator.ActiveSkillByName(name)
}

// -- MCP operations --

func (w *AppWorkspace) MCPGetStates() map[string]mcptools.ClientInfo {
	return mcptools.GetStates()
}

func (w *AppWorkspace) MCPRefreshPrompts(ctx context.Context, name string) {
	mcptools.RefreshPrompts(ctx, name)
}

func (w *AppWorkspace) MCPRefreshResources(ctx context.Context, name string) {
	mcptools.RefreshResources(ctx, name)
}

func (w *AppWorkspace) RefreshMCPTools(ctx context.Context, name string) {
	mcptools.RefreshTools(ctx, w.store, name)
}

func (w *AppWorkspace) MCPRoutes() ([]agenttools.MCPRouteInfo, bool) {
	if w.app.AgentCoordinator == nil {
		return nil, false
	}
	return w.app.AgentCoordinator.MCPRoutes()
}

func (w *AppWorkspace) MCPResources() []MCPResource {
	var out []MCPResource
	for server, resources := range mcptools.Resources() {
		for _, r := range resources {
			out = append(out, MCPResource{Server: server, URI: r.URI, Name: r.Name, MIMEType: r.MIMEType})
		}
	}
	slices.SortStableFunc(out, func(a, b MCPResource) int { return strings.Compare(a.Server, b.Server) })
	return out
}

func (w *AppWorkspace) ReadMCPResource(ctx context.Context, name, uri string) ([]MCPResourceContents, error) {
	contents, err := mcptools.ReadResource(ctx, w.store, name, uri)
	if err != nil {
		return nil, err
	}
	result := make([]MCPResourceContents, len(contents))
	for i, c := range contents {
		result[i] = MCPResourceContents{
			URI:      c.URI,
			MIMEType: c.MIMEType,
			Text:     c.Text,
			Blob:     c.Blob,
		}
	}
	return result, nil
}

func (w *AppWorkspace) GetMCPPrompt(clientID, promptID string, args map[string]string) (string, error) {
	// The UI calls this from a tea.Cmd, which has no context to pass in.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	result, err := mcptools.GetPromptMessages(ctx, w.store, clientID, promptID, args)
	if err != nil {
		return "", err
	}
	return strings.Join(result, " "), nil
}

func (w *AppWorkspace) EnableDockerMCP(ctx context.Context) error {
	mcpConfig, err := w.store.PrepareDockerMCPConfig()
	if err != nil {
		return err
	}

	if err := mcptools.InitializeSingle(ctx, config.DockerMCPName, w.store, nil); err != nil {
		disableErr := mcptools.DisableSingle(w.store, config.DockerMCPName)
		w.store.RemoveDockerMCPInMemory()
		return fmt.Errorf("failed to start docker MCP: %w", errors.Join(err, disableErr))
	}

	if err := w.store.PersistDockerMCPConfig(mcpConfig); err != nil {
		disableErr := mcptools.DisableSingle(w.store, config.DockerMCPName)
		w.store.RemoveDockerMCPInMemory()
		return fmt.Errorf("docker MCP started but failed to persist configuration: %w", errors.Join(err, disableErr))
	}

	return nil
}

func (w *AppWorkspace) DisableDockerMCP() error {
	if err := mcptools.DisableSingle(w.store, config.DockerMCPName); err != nil {
		return fmt.Errorf("failed to disable docker MCP: %w", err)
	}
	return w.store.DisableDockerMCP()
}

func (w *AppWorkspace) EnableMCP(ctx context.Context, name string) error {
	// Deferred servers need ConnectDeferred (timeout + retry); already
	// connected servers use InitializeSingle as before.
	info, ok := mcptools.GetState(name)
	if ok && info.State == mcptools.StateDeferred {
		return mcptools.ConnectDeferred(ctx, name, w.store)
	}
	return mcptools.InitializeSingle(ctx, name, w.store, nil)
}

func (w *AppWorkspace) DisableMCP(name string) error {
	return mcptools.DisableSingle(w.store, name)
}

// MCPAuthenticate runs the OAuth authorization-code flow for the named
// MCP server and, on success, reconnects it and rebuilds the
// orchestrator's tool list so the agent can call the server's tools.
func (w *AppWorkspace) MCPAuthenticate(
	ctx context.Context,
	name string,
	openURL func(string) error,
	progress func(mcpauth.Stage, string),
) error {
	mcpCfg, ok := w.store.Config().MCP[name]
	if !ok {
		return fmt.Errorf("MCP server %q not found in config", name)
	}
	if _, err := mcpauth.Authorize(ctx, mcpauth.Options{
		ServerName: name,
		Config:     mcpCfg,
		Resolver:   w.store.Resolver(),
		Queries:    w.app.Queries,
		Force:      true,
		OpenURL:    openURL,
		Progress:   progress,
	}); err != nil {
		return err
	}
	// Re-connect with the fresh token. The server is in StateError, so
	// ConnectDeferred's StateDeferred guard would no-op; go straight to
	// InitializeSingle.
	if err := mcptools.InitializeSingle(ctx, name, w.store, nil); err != nil {
		return err
	}
	// Reconnecting is not enough. updateState deleted this server's
	// entries from allTools/allPrompts/allResources when it entered
	// StateError (internal/agent/tools/mcp/init.go). InitializeSingle
	// re-registers them in the global registry, but the orchestrator's
	// own tool list — the one handed to the LLM — is only rebuilt by
	// coordinator.RefreshMCPTools. Without this call the palette reads
	// "connected" while every tool call fails.
	if w.app.AgentCoordinator != nil {
		return w.app.AgentCoordinator.RefreshMCPTools(ctx, name)
	}
	return nil
}

// -- Lifecycle --

func (w *AppWorkspace) Subscribe(program *tea.Program) {
	w.app.Subscribe(program)
}

func (w *AppWorkspace) Shutdown() {
	w.app.Shutdown()
}

// App returns the underlying app.App instance.
func (w *AppWorkspace) App() *app.App {
	return w.app
}

// Store returns the underlying config store.
func (w *AppWorkspace) Store() *config.ConfigStore {
	return w.store
}

// Compile-time check that AppWorkspace implements Workspace.
var _ Workspace = (*AppWorkspace)(nil)

// ErrReloadsItself refuses HostReload in a process that reloads itself.
var ErrReloadsItself = errors.New("this window reloads itself rather than a host")

// ReloadsHost reports false: this process runs its own agent.
func (w *AppWorkspace) ReloadsHost() bool { return false }

// HostReload fails with ErrReloadsItself.
func (w *AppWorkspace) HostReload(context.Context) error { return ErrReloadsItself }

// AgentDrain implements Workspace.
func (w *AppWorkspace) AgentDrain(ctx context.Context) (func(), error) {
	err := w.app.Drain(ctx, agent.DefaultDrainDeadline, agent.DrainOptions{})
	resume := sync.OnceFunc(func() {
		if err := w.app.ResumeAfterRestart(context.Background()); err != nil {
			slog.Error("Failed to resume after an abandoned reload", "error", err)
		}
	})
	return resume, err
}
