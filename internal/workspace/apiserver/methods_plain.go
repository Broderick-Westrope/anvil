package apiserver

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/pkg/browser"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type (
	idRef struct {
		ID string `json:"id"`
	}
	sessionRenameParams struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Custom bool   `json:"custom"`
	}
	sessionPinParams struct {
		ID     string `json:"id"`
		Pinned bool   `json:"pinned"`
		Note   string `json:"note"`
	}
	listUserParams struct {
		SessionID  string `json:"session_id"`
		WorkingDir string `json:"working_dir"`
	}
	leafParams struct {
		SessionID string `json:"session_id"`
		LeafID    string `json:"leaf_id"`
	}
	childRef struct {
		ChildSessionID string `json:"child_session_id"`
	}
	subagentSteerParams struct {
		ChildSessionID string `json:"child_session_id"`
		Text           string `json:"text"`
		Interrupt      bool   `json:"interrupt"`
	}
	steerRef struct {
		ChildSessionID string `json:"child_session_id"`
		ID             string `json:"id"`
	}
	cancelledResult struct {
		Cancelled bool `json:"cancelled"`
	}
	textResult struct {
		Text string `json:"text"`
	}
	leafResult struct {
		LeafID string `json:"leaf_id"`
	}
	branchSummaryStartParams struct {
		SessionID  string `json:"session_id"`
		FromLeafID string `json:"from_leaf_id"`
		TargetID   string `json:"target_id"`
		Agent      string `json:"agent"`
		Focus      string `json:"focus"`
		// ChildSessionID is the session the summarizer runs in, which the
		// client picks so it can show the run; generated when empty.
		ChildSessionID string `json:"child_session_id"`
	}
	runResult struct {
		RunID string `json:"run_id"`
	}
	summaryRef struct {
		SessionID string `json:"session_id"`
		SummaryID string `json:"summary_id"`
	}
	branchWorthParams struct {
		SessionID  string `json:"session_id"`
		FromLeafID string `json:"from_leaf_id"`
		TargetID   string `json:"target_id"`
	}
	worthResult struct {
		Worth bool `json:"worth"`
	}
	defaultSmallParams struct {
		Provider string `json:"provider"`
	}
	sinceParams struct {
		// Since is Unix ms; 0 counts from the start.
		Since int64 `json:"since"`
	}
	countResult struct {
		Count int `json:"count"`
	}
	fileParams struct {
		SessionID string `json:"session_id"`
		Path      string `json:"path"`
	}
	readAtResult struct {
		// ReadAt is Unix ms, or 0 when the session never read the file.
		ReadAt int64 `json:"read_at"`
	}
	pathParams struct {
		Path string `json:"path"`
	}
	promptResult struct {
		Prompt string `json:"prompt"`
	}
	mcpRefreshParams struct {
		Name string `json:"name"`
		// What is tools, prompts or resources.
		What string `json:"what"`
	}
	mcpResourceParams struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}
	mcpPromptParams struct {
		ClientID string            `json:"client_id"`
		PromptID string            `json:"prompt_id"`
		Args     map[string]string `json:"args"`
	}
	mcpDockerParams struct {
		Enabled bool `json:"enabled"`
	}
	mcpEnableParams struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	mcpNameRef struct {
		Name string `json:"name"`
	}
)

// plainMethods carries Workspace methods that map one to one onto a call.
func (s *Server) plainMethods() map[string]method {
	read := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, agentAllowed: true}
	}
	human := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, mutates: true}
	}
	return map[string]method{
		"session.rename": human(handle(s.sessionRename)),
		"session.pin":    human(handle(s.sessionPin)),
		"session.delete": human(handle(s.sessionDelete)),

		"message.list_user":      read(handle(s.messageListUser)),
		"message.branch_path":    read(handle(s.messageBranchPath)),
		"message.tree":           read(handle(s.messageTree)),
		"session.move_leaf":      human(handle(s.sessionMoveLeaf)),
		"message.write_metadata": human(handle(s.messageWriteMetadata)),

		"subagent.steer":           human(handle(s.subagentSteer)),
		"subagent.cancel":          human(handle(s.subagentCancel)),
		"subagent_call.get":        read(handle(s.subagentCallGet)),
		"subagent.steer_remove":    human(handle(s.subagentSteerRemove)),
		"subagent.steer_take_back": human(handle(s.subagentSteerTakeBack)),
		"session.regenerate_title": human(handle(s.sessionRegenerateTitle)),
		"session.compact":          human(handle(s.sessionCompact)),
		"session.carry_results":    human(handle(s.sessionCarryResults)),

		"branch_summary.start":   human(handle(s.branchSummaryStart)),
		"branch_summary.cancel":  human(handle(s.branchSummaryCancel)),
		"branch_summary.discard": human(handle(s.branchSummaryDiscard)),
		"branch_summary.agents":  read(handle(s.branchSummaryAgents)),
		"branch_summary.worth":   read(handle(s.branchSummaryWorth)),

		"model.default_small":         read(handle(s.modelDefaultSmall)),
		"permission.unresolved_count": read(handle(s.permissionUnresolvedCount)),
		"filetracker.record_read":     human(handle(s.filetrackerRecordRead)),
		"filetracker.last_read":       read(handle(s.filetrackerLastRead)),
		"filetracker.list":            read(handle(s.filetrackerList)),
		"lsp.start":                   human(handle(s.lspStart)),
		"project.init_prompt":         read(handle(s.projectInitPrompt)),

		"mcp.refresh":       human(handle(s.mcpRefresh)),
		"mcp.routes":        read(handle(s.mcpRoutes)),
		// Reading resources and prompts calls MCP servers with the user's
		// credentials, which an agent's own tool asks permission for.
		"mcp.resource_read": human(handle(s.mcpResourceRead)),
		"mcp.prompt_get":    human(handle(s.mcpPromptGet)),
		"mcp.docker_set":    human(handle(s.mcpDockerSet)),
		"mcp.set_enabled":   human(handle(s.mcpSetEnabled)),
		"mcp.authenticate":  human(handle(s.mcpAuthenticate)),
	}
}

func (s *Server) sessionRename(ctx context.Context, _ *callContext, p sessionRenameParams) (api.Session, error) {
	if err := s.ws.RenameSession(ctx, p.ID, p.Title, p.Custom); err != nil {
		return api.Session{}, err
	}
	sess, err := s.ws.GetSession(ctx, p.ID)
	if err != nil {
		return api.Session{}, err
	}
	return apiconv.Session(sess), nil
}

func (s *Server) sessionPin(ctx context.Context, _ *callContext, p sessionPinParams) (empty, error) {
	return empty{}, s.ws.SetSessionPin(ctx, p.ID, p.Pinned, p.Note)
}

func (s *Server) sessionDelete(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.DeleteSession(ctx, p.ID)
}

// messageListUser lists the session's prompts, or with no session those
// of every session in working_dir.
func (s *Server) messageListUser(ctx context.Context, _ *callContext, p listUserParams) ([]api.Message, error) {
	var msgs []message.Message
	var err error
	if p.SessionID != "" {
		msgs, err = s.ws.ListUserMessages(ctx, p.SessionID)
	} else {
		msgs, err = s.ws.ListUserMessagesByWorkingDir(ctx, p.WorkingDir)
	}
	if err != nil {
		return nil, err
	}
	return apiconv.Messages(msgs)
}

// messageBranchPath flushes first, as messageList does, so every message
// event after its cursor is newer than what it returns.
func (s *Server) messageBranchPath(ctx context.Context, _ *callContext, p leafParams) (api.Messages, error) {
	if err := s.app.Messages.FlushAll(ctx); err != nil {
		return api.Messages{}, err
	}
	head := s.j.Head()
	msgs, err := s.ws.GetBranchPath(ctx, p.LeafID)
	if err != nil {
		return api.Messages{}, err
	}
	wire, err := apiconv.Messages(msgs)
	if err != nil {
		return api.Messages{}, err
	}
	return api.Messages{Messages: wire, Seq: s.j.Cursor(head)}, nil
}

func (s *Server) messageTree(ctx context.Context, _ *callContext, p sessionRef) ([]api.Message, error) {
	msgs, err := s.ws.GetAllSessionMessages(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	return apiconv.Messages(msgs)
}

func (s *Server) sessionMoveLeaf(ctx context.Context, _ *callContext, p leafParams) (empty, error) {
	return empty{}, s.ws.MoveLeaf(ctx, p.SessionID, p.LeafID)
}

func (s *Server) messageWriteMetadata(ctx context.Context, _ *callContext, p api.MetadataEntry) (empty, error) {
	params, err := apiconv.FromMetadataEntry(p)
	if err != nil {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: err.Error()}
	}
	return empty{}, s.ws.WriteMetadataEntry(ctx, p.SessionID, params)
}

// subagentSteer queues the client's steer, so the text goes back to that
// client if the call never reads it.
func (s *Server) subagentSteer(_ context.Context, call *callContext, p subagentSteerParams) (empty, error) {
	if steerer, ok := s.app.AgentCoordinator.(agent.ClientSteerer); ok && call.client != "" {
		return empty{}, steerer.SteerSubagentFrom(p.ChildSessionID, p.Text, p.Interrupt, call.client)
	}
	return empty{}, s.ws.AgentSteerSubagent(p.ChildSessionID, p.Text, p.Interrupt)
}

func (s *Server) subagentCancel(_ context.Context, _ *callContext, p childRef) (cancelledResult, error) {
	return cancelledResult{Cancelled: s.ws.AgentCancelSubagent(p.ChildSessionID)}, nil
}

func (s *Server) subagentCallGet(ctx context.Context, _ *callContext, p idRef) (api.StoredSubagentCall, error) {
	call, err := s.ws.GetSubagentCall(ctx, p.ID)
	if err != nil {
		return api.StoredSubagentCall{}, err
	}
	return apiconv.StoredSubagentCall(call), nil
}

func (s *Server) subagentSteerRemove(_ context.Context, _ *callContext, p steerRef) (empty, error) {
	return empty{}, s.ws.AgentRemoveSubagentSteer(p.ChildSessionID, p.ID)
}

func (s *Server) subagentSteerTakeBack(_ context.Context, _ *callContext, p steerRef) (textResult, error) {
	text, err := s.ws.AgentTakeBackSubagentSteer(p.ChildSessionID, p.ID)
	if err != nil {
		return textResult{}, err
	}
	return textResult{Text: text}, nil
}

func (s *Server) sessionRegenerateTitle(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.AgentRegenerateTitle(ctx, p.ID)
}

func (s *Server) sessionCompact(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.AgentSummarize(ctx, p.ID)
}

func (s *Server) sessionCarryResults(ctx context.Context, _ *callContext, p idRef) (leafResult, error) {
	leaf, err := s.ws.AgentCarryResults(ctx, p.ID)
	if err != nil {
		return leafResult{}, err
	}
	return leafResult{LeafID: leaf}, nil
}

func (s *Server) branchSummaryStart(_ context.Context, _ *callContext, p branchSummaryStartParams) (runResult, error) {
	id, err := s.ws.AgentStartBranchSummary(agent.BranchSummaryRequest{
		SessionID: p.SessionID, FromLeafID: p.FromLeafID, TargetID: p.TargetID,
		Agent: p.Agent, Focus: p.Focus, ChildSessionID: p.ChildSessionID,
	})
	if err != nil {
		return runResult{}, err
	}
	return runResult{RunID: id}, nil
}

func (s *Server) branchSummaryCancel(_ context.Context, _ *callContext, p sessionRef) (empty, error) {
	s.ws.AgentCancelBranchSummary(p.SessionID)
	return empty{}, nil
}

func (s *Server) branchSummaryDiscard(ctx context.Context, _ *callContext, p summaryRef) (empty, error) {
	return empty{}, s.ws.AgentDiscardBranchSummary(ctx, p.SessionID, p.SummaryID)
}

func (s *Server) branchSummaryAgents(context.Context, *callContext, empty) ([]string, error) {
	agents := s.ws.AgentBranchSummarizers()
	if agents == nil {
		agents = []string{}
	}
	return agents, nil
}

// branchSummaryWorth takes session_id for symmetry with the other calls;
// the leaves alone decide.
func (s *Server) branchSummaryWorth(ctx context.Context, _ *callContext, p branchWorthParams) (worthResult, error) {
	worth, err := s.ws.AgentBranchWorthSummarizing(ctx, p.FromLeafID, p.TargetID)
	if err != nil {
		return worthResult{}, err
	}
	return worthResult{Worth: worth}, nil
}

// modelDefaultSmall sends the selected model as the config stores it.
func (s *Server) modelDefaultSmall(_ context.Context, _ *callContext, p defaultSmallParams) (config.SelectedModel, error) {
	return s.ws.GetDefaultSmallModel(p.Provider), nil
}

func (s *Server) permissionUnresolvedCount(ctx context.Context, _ *callContext, p sinceParams) (countResult, error) {
	n, err := s.ws.PermissionUnresolvedCount(ctx, apiconv.FromUnixMillis(p.Since))
	if err != nil {
		return countResult{}, err
	}
	return countResult{Count: n}, nil
}

func (s *Server) filetrackerRecordRead(ctx context.Context, _ *callContext, p fileParams) (empty, error) {
	s.ws.FileTrackerRecordRead(ctx, p.SessionID, p.Path)
	return empty{}, nil
}

func (s *Server) filetrackerLastRead(ctx context.Context, _ *callContext, p fileParams) (readAtResult, error) {
	return readAtResult{ReadAt: apiconv.UnixMillis(s.ws.FileTrackerLastReadTime(ctx, p.SessionID, p.Path))}, nil
}

func (s *Server) filetrackerList(ctx context.Context, _ *callContext, p sessionRef) ([]string, error) {
	paths, err := s.ws.FileTrackerListReadFiles(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	if paths == nil {
		paths = []string{}
	}
	return paths, nil
}

func (s *Server) lspStart(ctx context.Context, _ *callContext, p pathParams) (empty, error) {
	s.ws.LSPStart(ctx, p.Path)
	return empty{}, nil
}

func (s *Server) projectInitPrompt(context.Context, *callContext, empty) (promptResult, error) {
	prompt, err := s.ws.InitializePrompt()
	if err != nil {
		return promptResult{}, err
	}
	return promptResult{Prompt: prompt}, nil
}

// mcpRefreshers are mcp.refresh's kinds of refresh.
var mcpRefreshers = map[string]func(workspace.Workspace, context.Context, string){
	"tools":     workspace.Workspace.RefreshMCPTools,
	"prompts":   workspace.Workspace.MCPRefreshPrompts,
	"resources": workspace.Workspace.MCPRefreshResources,
}

func (s *Server) mcpRefresh(ctx context.Context, _ *callContext, p mcpRefreshParams) (empty, error) {
	refresh, ok := mcpRefreshers[p.What]
	if !ok {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("unknown refresh %q; want tools, prompts or resources", p.What)}
	}
	refresh(s.ws, ctx, p.Name)
	return empty{}, nil
}

func (s *Server) mcpRoutes(context.Context, *callContext, empty) (api.MCPRoutes, error) {
	return apiconv.MCPRoutes(s.ws.MCPRoutes()), nil
}

func (s *Server) mcpResourceRead(ctx context.Context, _ *callContext, p mcpResourceParams) ([]api.MCPResourceContents, error) {
	contents, err := s.ws.ReadMCPResource(ctx, p.Name, p.URI)
	if err != nil {
		return nil, err
	}
	out := make([]api.MCPResourceContents, 0, len(contents))
	for _, c := range contents {
		out = append(out, api.MCPResourceContents{URI: c.URI, MIMEType: c.MIMEType, Text: c.Text, Blob: c.Blob})
	}
	return out, nil
}

func (s *Server) mcpPromptGet(_ context.Context, _ *callContext, p mcpPromptParams) (textResult, error) {
	text, err := s.ws.GetMCPPrompt(p.ClientID, p.PromptID, p.Args)
	if err != nil {
		return textResult{}, err
	}
	return textResult{Text: text}, nil
}

// mcpDockerSet and mcpSetEnabled change which MCP tools the agent has, so
// they rebuild its models as a config write does.
func (s *Server) mcpDockerSet(ctx context.Context, _ *callContext, p mcpDockerParams) (api.ConfigWriteResult, error) {
	var err error
	if p.Enabled {
		err = s.ws.EnableDockerMCP(ctx)
	} else {
		err = s.ws.DisableDockerMCP()
	}
	if err != nil {
		return api.ConfigWriteResult{}, err
	}
	return s.configWritten(ctx, true), nil
}

func (s *Server) mcpSetEnabled(ctx context.Context, _ *callContext, p mcpEnableParams) (api.ConfigWriteResult, error) {
	var err error
	if p.Enabled {
		err = s.ws.EnableMCP(ctx, p.Name)
	} else {
		err = s.ws.DisableMCP(p.Name)
	}
	if err != nil {
		return api.ConfigWriteResult{}, err
	}
	return s.configWritten(ctx, true), nil
}

// mcpAuthenticate runs the OAuth flow on this host, opening its browser,
// and records each stage as an mcp_auth.progress event. The call returns
// when the flow ends.
func (s *Server) mcpAuthenticate(ctx context.Context, _ *callContext, p mcpNameRef) (empty, error) {
	progress := func(stage mcpauth.Stage, detail string) {
		s.rec.record(api.EventMCPAuthProgress, api.ClassState, api.ScopeProject, "mcp_auth:"+p.Name,
			api.MCPAuthProgress{Name: p.Name, Stage: apiconv.MCPAuthStage(stage), Detail: detail})
	}
	return empty{}, s.ws.MCPAuthenticate(ctx, p.Name, browser.OpenURL, progress)
}
