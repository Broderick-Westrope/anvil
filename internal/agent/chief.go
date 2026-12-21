package agent

import (
	"context"
	_ "embed"
	"fmt"
	"maps"
	"strings"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

const (
	// orchestratorDepth is the depth an ordinary process's top-level
	// sessions run at; delegation takes one level per call.
	orchestratorDepth = 3
	// chiefDepth is the chief's depth, one above an orchestrator's, so
	// its leads keep an orchestrator's full delegation depth.
	chiefDepth = 4
)

// chiefID is the chief session when this process holds the chief lease,
// or "".
func (c *coordinator) chiefID() string {
	if c.cfg == nil {
		return ""
	}
	return c.cfg.Overrides().ChiefSessionID
}

// chiefMode reports whether this process holds the chief lease.
func (c *coordinator) chiefMode() bool {
	return c.chiefID() != ""
}

// isOrchestratorRole reports whether name is configured as the
// orchestrator is: the orchestrator itself or a lead.
func isOrchestratorRole(name string) bool {
	return name == config.AgentOrchestrator || name == config.AgentLead
}

// rootDepth is the depth top-level sessions run at.
func (c *coordinator) rootDepth() int {
	if c.chiefMode() {
		return chiefDepth
	}
	return orchestratorDepth
}

// userFacing reports whether agentName at depth works for the user rather
// than for another agent: the top-level agent and leads. They get the
// user's hooks, the todo reminder and diagram checks; specialists don't.
func (c *coordinator) userFacing(agentName string, depth int) bool {
	return depth == c.rootDepth() || agentName == config.AgentLead
}

// errOnlyChiefStartsLeads refuses a lead started or resumed anywhere but
// in the chief.
const errOnlyChiefStartsLeads = "only the chief of staff can start or resume a lead"

var (
	//go:embed templates/lead.md
	leadSection string
	//go:embed templates/chief.md
	chiefSection string
)

// errChiefDelegatesToLeads refuses the chief anything but a lead.
const errChiefDelegatesToLeads = "the chief delegates only to leads; start a lead instead"

// isChief reports whether agentName at depth is the chief: the top-level
// orchestrator of a chief process.
func (c *coordinator) isChief(agentName string, depth int) bool {
	return c.chiefMode() && depth == chiefDepth && agentName == config.AgentOrchestrator
}

// withLeadAgent adds the lead role to agents in a chief process. A lead is
// configured as the orchestrator is, so it gets the orchestrator's tools.
func (c *coordinator) withLeadAgent(agents map[string]config.Agent) map[string]config.Agent {
	orch, ok := agents[config.AgentOrchestrator]
	if !ok || !c.chiefMode() {
		return agents
	}
	agents = maps.Clone(agents)
	orch.ID, orch.Name = config.AgentLead, "Lead"
	agents[config.AgentLead] = orch
	return agents
}

// leadOnChiefModel reports whether lead has no model override of its own,
// so it runs on the chief's model.
func (c *coordinator) leadOnChiefModel(lead config.Agent) bool {
	orch, ok := c.orchestratorConfig()
	return ok && lead.Model == orch.Model
}

// roleSection is the prompt section agentName's role adds at depth, or ""
// when it adds none.
func (c *coordinator) roleSection(agentName string, depth int, cmds []commands.CustomCommand) string {
	switch {
	case c.isChief(agentName, depth):
		return joinSections(chiefSection, availableCommandsBlock(cmds, false))
	case agentName == config.AgentLead:
		return joinSections(leadSection, availableCommandsBlock(cmds, true))
	}
	return ""
}

// chiefDeniedTools are the built-in tools the chief goes without, so it
// hands work to leads instead of doing it itself.
var chiefDeniedTools = []string{
	tools.EditToolName, tools.MultiEditToolName, tools.WriteToolName,
	tools.DownloadToolName, tools.RenameToolName,
}

// terminalMCPServer is the MCP server that drives terminals: a shell with
// no timeout or output cap, so the chief doesn't get it.
const terminalMCPServer = "terminal"

// toolAccess returns the access rules for agent at depth: its config's,
// less what its role withholds.
func (c *coordinator) toolAccess(agent config.Agent, depth int) (toolAccess, error) {
	access, err := newToolAccess(agent, c.cfg.Config().Options)
	if c.isChief(agent.ID, depth) {
		access.deniedTools = chiefDeniedTools
		access.deniedMCPServers = []string{terminalMCPServer}
	}
	return access, err
}

func (c *coordinator) bashTool(agentID string, depth int, spillDir string) fantasy.AgentTool {
	if c.isChief(agentID, depth) {
		return tools.NewChiefBashTool(c.permissions, c.cfg.WorkingDir(), spillDir, c.herdrTab)
	}
	jobWakes := c.jobWakeEnabled
	if agentID == config.AgentLead {
		jobWakes = func() bool { return true }
	}
	return tools.NewBashTool(c.permissions, c.cfg.WorkingDir(), spillDir, jobWakes, c.herdrTab)
}

// joinSections joins the non-empty prompt sections with a blank line.
func joinSections(sections ...string) string {
	var kept []string
	for _, s := range sections {
		if s = strings.TrimSpace(s); s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, "\n\n")
}

const (
	// leadHandleWords and leadHandleLen bound a lead's handle.
	leadHandleWords = 4
	leadHandleLen   = 40
)

// leadHandle derives a lead's preferred handle from its task description,
// like a topic phrase: "HERDR env leak" becomes "herdr-env-leak". It is ""
// when the description has no letters or digits, and the handle falls back
// to lead-<hex>.
func leadHandle(description string) string {
	words := strings.FieldsFunc(strings.ToLower(description), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	var handle string
	for _, word := range words[:min(len(words), leadHandleWords)] {
		next := word
		if handle != "" {
			next = handle + "-" + word
		}
		if len(next) > leadHandleLen {
			break
		}
		handle = next
	}
	if handle == "" && len(words) > 0 {
		handle = words[0][:min(len(words[0]), leadHandleLen)]
	}
	return handle
}

// refuseRun refuses a top-level run (Run, RunWake, Summarize) of sessionID:
// in the chief's process, of any top-level session but the chief's, so
// leads are never started under an ordinary one; elsewhere, of the
// chief's session. A lead's session is refused everywhere, since only the
// chief's resume path runs it.
func (c *coordinator) refuseRun(ctx context.Context, sessionID string) error {
	if !c.chiefMode() {
		if err := session.RefuseChiefWrite(ctx, c.sessions, false, sessionID); err != nil {
			return err
		}
		return c.refuseLeadRun(ctx, sessionID)
	}
	if sessionID == c.chiefID() {
		return nil
	}
	sess, err := c.sessions.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("load session %s: %w", sessionID, err)
	}
	if sess.ParentSessionID == "" {
		return ErrOnlyChiefSessionRuns
	}
	return c.refuseLeadRun(ctx, sessionID)
}

// refuseLeadRun refuses a top-level run of a lead's session, and of any
// child session it can't tell isn't one. A lead's session is a task
// call's, so a session whose ID isn't one is never looked up.
func (c *coordinator) refuseLeadRun(ctx context.Context, sessionID string) error {
	if !c.sessions.IsAgentToolSession(sessionID) {
		return nil
	}
	_, ok, err := c.sessions.GetLead(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("check whether session %s is a lead's: %w", sessionID, err)
	}
	if ok {
		return ErrLeadRunsUnderChief
	}
	return nil
}

// todosTool is the todos tool, whose list is the user's Today for the chief.
func (c *coordinator) todosTool(agentName string, depth int) fantasy.AgentTool {
	if c.isChief(agentName, depth) {
		return tools.NewTodosTool(c.sessions, tools.WithToday())
	}
	return tools.NewTodosTool(c.sessions)
}
