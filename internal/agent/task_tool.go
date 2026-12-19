package agent

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

var (
	//go:embed templates/task_tool.md
	taskToolDescription string
	//go:embed templates/task_tool_background.md
	taskToolBackgroundDescription string
)

// TaskParams holds the parameters for the orchestrator's task tool.
type TaskParams struct {
	Prompt          string `json:"prompt" jsonschema:"description=The task for the agent to perform. When resuming, the follow-up message for it,required"`
	SubagentType    string `json:"subagent_type,omitempty" jsonschema:"description=The type of specialized agent to use for this task. Required unless resuming"`
	Description     string `json:"description" jsonschema:"description=A short (3-5 words) description of the task"`
	Model           string `json:"model,omitempty" jsonschema:"description=Rarely needed. Overrides the agent's configured model (exact provider/model ID). Omit unless you have a specific reason to deviate from the agent's tuned default."`
	Resume          string `json:"resume,omitempty" jsonschema:"description=The subagent_id of a subagent you spawned earlier in this session. Continues it with its history instead of starting a new one"`
	RunInBackground bool   `json:"run_in_background,omitempty" jsonschema:"description=Return the subagent_id at once and deliver the result later as a notice"`
}

// TaskDelivery is how a task call reached its subagent, when it didn't
// run it in the foreground.
type TaskDelivery string

const (
	// TaskDeliveryQueued is a resume of a running subagent: its prompt was
	// queued for the subagent's next step.
	TaskDeliveryQueued TaskDelivery = "queued"
	// TaskDeliveryBackground is a call that started its subagent, or
	// resumed a stopped one, in the background.
	TaskDeliveryBackground TaskDelivery = "background"
)

// TaskResponseMetadata is the metadata of a task call's result that
// delivered its prompt without running the subagent in the foreground.
type TaskResponseMetadata struct {
	Delivery TaskDelivery `json:"delivery"`
	// ChildSessionID is the subagent's session.
	ChildSessionID string `json:"child_session_id"`
}

// withDelivery attaches how a task call delivered its prompt to resp.
func withDelivery(resp fantasy.ToolResponse, delivery TaskDelivery, childSessionID string) fantasy.ToolResponse {
	return fantasy.WithResponseMetadata(resp, TaskResponseMetadata{Delivery: delivery, ChildSessionID: childSessionID})
}

// subagentTaskParams are a subagent's task tool parameters. Subagents
// can't run task calls in the background: nothing wakes them to receive
// the result.
type subagentTaskParams struct {
	Prompt       string `json:"prompt" jsonschema:"description=The task for the agent to perform. When resuming, the follow-up message for it,required"`
	SubagentType string `json:"subagent_type,omitempty" jsonschema:"description=The type of specialized agent to use for this task. Required unless resuming"`
	Description  string `json:"description" jsonschema:"description=A short (3-5 words) description of the task"`
	Model        string `json:"model,omitempty" jsonschema:"description=Rarely needed. Overrides the agent's configured model (exact provider/model ID). Omit unless you have a specific reason to deviate from the agent's tuned default."`
	Resume       string `json:"resume,omitempty" jsonschema:"description=The subagent_id of a subagent you spawned earlier in this session. Continues it with its history instead of starting a new one"`
}

const (
	TaskToolName = "task"
)

// taskTool builds the task delegation tool for the given caller agent.
// callerName is the agent's own ID (e.g. "orchestrator"); callerDepth is its
// current delegation depth (rootDepth for the top-level agent).
func (c *coordinator) taskTool(ctx context.Context, callerName string, callerDepth int) (fantasy.AgentTool, error) {
	run := c.runTask(callerName, callerDepth)
	if c.isChief(callerName, callerDepth) {
		return fantasy.NewParallelAgentTool(TaskToolName, chiefTaskToolDescription, c.runChiefTask(run)), nil
	}
	if callerName != config.AgentOrchestrator {
		return fantasy.NewParallelAgentTool(TaskToolName, taskToolDescription,
			func(ctx context.Context, params subagentTaskParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
				return run(ctx, taskRequest{TaskParams: TaskParams{
					Prompt: params.Prompt, SubagentType: params.SubagentType, Description: params.Description,
					Model: params.Model, Resume: params.Resume,
				}}, call)
			}), nil
	}
	return fantasy.NewParallelAgentTool(TaskToolName, taskToolDescription+"\n"+taskToolBackgroundDescription,
		func(ctx context.Context, params TaskParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return run(ctx, taskRequest{TaskParams: params}, call)
		}), nil
}

// taskRequest is a task call as runTask handles it: the orchestrator's
// params, and for a lead started on a command, its leads row fields.
type taskRequest struct {
	TaskParams
	lead session.Lead
}

// runTask runs one task tool call made by callerName at callerDepth.
func (c *coordinator) runTask(callerName string, callerDepth int) func(context.Context, taskRequest, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return func(ctx context.Context, req taskRequest, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
		params := req.TaskParams
		if params.Prompt == "" {
			return fantasy.NewTextErrorResponse("prompt is required"), nil
		}
		if resumingDeferred(ctx) {
			if continued, resp, err := c.continueStoppedCall(ctx, callerDepth, call); continued {
				return resp, err
			}
		}
		if params.Resume != "" {
			return refusedAsText(c.resumeSubagent(ctx, callerName, callerDepth, params, resumeOptions{}, call))
		}
		if params.SubagentType == "" {
			return fantasy.NewTextErrorResponse("subagent_type is required"), nil
		}

		if refusal := c.delegationRefusal(callerName, callerDepth, params.SubagentType); refusal != "" {
			return fantasy.NewTextErrorResponse(refusal), nil
		}
		params.Model = c.usableModelOverride(params.SubagentType, params.Model)
		forced := params.SubagentType == config.AgentLead && !params.RunInBackground

		sessionID, agentMessageID, err := subAgentOrigin(ctx)
		if err != nil {
			return fantasy.ToolResponse{}, err
		}

		// Lazily build (or reuse) the target agent at depth-1.
		targetDepth := callerDepth - 1
		agent, err := c.getOrBuildAgent(ctx, params.SubagentType, targetDepth, params.Model)
		if err != nil {
			return fantasy.ToolResponse{}, fmt.Errorf("building agent %q: %w", params.SubagentType, err)
		}

		// Truncate the prompt for logging.
		promptSummary := params.Prompt[:min(len(params.Prompt), 100)]
		slog.Info("Delegating to agent",
			"agent", params.SubagentType,
			"depth", targetDepth,
			"model_override", params.Model,
			"task_summary", promptSummary,
		)

		return c.runSubAgent(ctx, subAgentParams{
			Agent:          agent,
			AgentType:      params.SubagentType,
			Depth:          targetDepth,
			SessionID:      sessionID,
			AgentMessageID: agentMessageID,
			ToolCallID:     call.ID,
			Prompt:         params.Prompt,
			SessionTitle:   params.Description,
			Background:     params.RunInBackground || forced,
			Lead:           req.lead,
		})
	}
}

// delegationRefusal returns why callerName at callerDepth may not delegate
// to target, or "" when it may. Only the chief starts leads. The target
// must be a configured agent, and callers other than the orchestrator and
// leads may only delegate to the agents listed in their delegates_to
// frontmatter.
func (c *coordinator) delegationRefusal(callerName string, callerDepth int, target string) string {
	chief := c.isChief(callerName, callerDepth)
	if target == config.AgentLead && !chief {
		return errOnlyChiefStartsLeads
	}
	if chief && target != config.AgentLead {
		return errChiefDelegatesToLeads
	}
	// Snapshot what's needed under orchestratorMu, which ReloadPlugins
	// holds while swapping these maps.
	c.orchestratorMu.RLock()
	_, configured := c.agentConfigs[target]
	var validTypes []string
	if !configured {
		validTypes = make([]string, 0, len(c.agentConfigs))
		for name := range c.agentConfigs {
			if !isOrchestratorRole(name) && !c.agentMDs[name].BranchSummarizer {
				validTypes = append(validTypes, name)
			}
		}
	}
	callerMD, hasMD := c.agentMDs[callerName]
	summarizer := c.agentMDs[target].BranchSummarizer
	c.orchestratorMu.RUnlock()

	if summarizer {
		return fmt.Sprintf("agent %q summarizes branches and can't be delegated to", target)
	}
	if !configured {
		slices.Sort(validTypes)
		return fmt.Sprintf("unknown subagent_type %q; valid types: %s", target, strings.Join(validTypes, ", "))
	}
	if !isOrchestratorRole(callerName) && hasMD && !slices.Contains(callerMD.DelegatesTo, target) {
		return fmt.Sprintf("agent %q is not allowed to delegate to %q; allowed: %s",
			callerName, target, strings.Join(callerMD.DelegatesTo, ", "))
	}
	return ""
}

// usableModelOverride returns the model override for agent, or "" when it
// doesn't resolve. An unresolvable override (typically a hallucinated
// model ID) would otherwise fall through to the global large model,
// silently promoting a cheap specialist onto the most expensive model
// available. Dropping it instead keeps the agent on its configured
// default.
func (c *coordinator) usableModelOverride(agent, model string) string {
	if model == "" {
		return ""
	}
	candidate := config.Agent{ID: agent, Model: model}
	if _, err := config.ResolveAgentModel(candidate, c.cfg.Config()); err != nil {
		slog.Warn("Ignoring invalid model override; using the agent's configured model",
			"agent", agent,
			"model_override", model,
			"error", err,
		)
		return ""
	}
	return model
}

// subAgentOrigin returns the session and assistant message a sub-agent
// tool call came from. The sub-agent's child session hangs off them.
func subAgentOrigin(ctx context.Context) (string, string, error) {
	sessionID := tools.GetSessionFromContext(ctx)
	if sessionID == "" {
		return "", "", errors.New("session id missing from context")
	}
	agentMessageID := tools.GetMessageFromContext(ctx)
	if agentMessageID == "" {
		return "", "", errors.New("agent message id missing from context")
	}
	return sessionID, agentMessageID, nil
}

// resumeSubagent continues a direct child subagent of the calling session
// with params.Prompt and opts, on the agent type and model it was stored
// with.
func (c *coordinator) resumeSubagent(ctx context.Context, callerName string, callerDepth int, params TaskParams, opts resumeOptions, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	sessionID, agentMessageID, err := subAgentOrigin(ctx)
	if err != nil {
		return fantasy.ToolResponse{}, err
	}
	sub, refusal := c.resumableSubagent(ctx, sessionID, params)
	if refusal != "" {
		return fantasy.NewTextErrorResponse(refusal), nil
	}
	if !c.chiefMode() && sub.AgentType == config.AgentLead {
		return fantasy.NewTextErrorResponse(errOnlyChiefStartsLeads), nil
	}
	override, refusal := c.storedModelOverride(sub)
	if refusal != "" {
		return fantasy.NewTextErrorResponse(refusal), nil
	}
	if refusal := c.delegationRefusal(callerName, callerDepth, sub.AgentType); refusal != "" {
		return fantasy.NewTextErrorResponse(refusal), nil
	}
	depth := callerDepth - 1
	agent, err := c.getOrBuildAgent(ctx, sub.AgentType, depth, override)
	if err != nil {
		return fantasy.ToolResponse{}, fmt.Errorf("building agent %q: %w", sub.AgentType, err)
	}
	slog.Info("Resuming subagent", "subagent_id", sub.Handle, "agent", sub.AgentType, "depth", depth)
	forced := sub.AgentType == config.AgentLead && !params.RunInBackground
	return c.runSubAgent(ctx, subAgentParams{
		Agent:          agent,
		AgentType:      sub.AgentType,
		Depth:          sub.Depth,
		SessionID:      sessionID,
		AgentMessageID: agentMessageID,
		ToolCallID:     call.ID,
		Prompt:         params.Prompt,
		SessionTitle:   params.Description,
		Resume:         &sub,
		Background:     params.RunInBackground || forced,
		resumeOptions:  opts,
	})
}

// resumableSubagent looks up the subagent params.Resume names among the
// direct children of sessionID, or says why it can't be resumed.
func (c *coordinator) resumableSubagent(ctx context.Context, sessionID string, params TaskParams) (session.Subagent, string) {
	sub, err := c.sessions.GetSubagentByHandle(ctx, sessionID, params.Resume)
	if errors.Is(err, sql.ErrNoRows) {
		if child, getErr := c.sessions.Get(ctx, params.Resume); getErr == nil && child.ParentSessionID == sessionID {
			return session.Subagent{}, fmt.Sprintf("subagent %q was created before subagents could be resumed; start a new one", params.Resume)
		}
		return session.Subagent{}, fmt.Sprintf("unknown subagent_id %q: no subagent this session spawned has it", params.Resume)
	}
	if err != nil {
		return session.Subagent{}, fmt.Sprintf("look up subagent_id %q: %s", params.Resume, err)
	}
	if params.SubagentType != "" && params.SubagentType != sub.AgentType {
		return session.Subagent{}, fmt.Sprintf("subagent_id %q is a %q subagent, not %q; omit subagent_type to resume it", sub.Handle, sub.AgentType, params.SubagentType)
	}
	if stored := sub.Provider + "/" + sub.Model; params.Model != "" && params.Model != stored {
		return session.Subagent{}, fmt.Sprintf("subagent_id %q runs on %q; omit model to resume it", sub.Handle, stored)
	}
	return sub, ""
}

// storedModelOverride returns the model override that rebuilds sub's agent
// on the model it was stored with ("" when that's the agent's default), or
// says why it can't.
func (c *coordinator) storedModelOverride(sub session.Subagent) (string, string) {
	c.orchestratorMu.RLock()
	agentCfg, ok := c.agentConfigs[sub.AgentType]
	c.orchestratorMu.RUnlock()
	if !ok {
		return "", fmt.Sprintf("subagent_id %q can't be resumed: its agent %q is no longer configured", sub.Handle, sub.AgentType)
	}
	stored := sub.Provider + "/" + sub.Model
	// Resolution fails unless the provider is configured and has the model.
	if _, err := config.ResolveAgentModel(config.Agent{ID: sub.AgentType, Model: stored}, c.cfg.Config()); err != nil {
		return "", fmt.Sprintf("subagent_id %q can't be resumed: its model %q is no longer available", sub.Handle, stored)
	}
	if def, err := config.ResolveAgentModel(agentCfg, c.cfg.Config()); err == nil && def.Provider+"/"+def.Model == stored {
		return "", ""
	}
	return stored, ""
}
