package prompt

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// AgentMD holds the parsed content of an agent description file.
type AgentMD struct {
	// Name is the agent identifier (e.g. "explorer", "fixer").
	Name string

	// DelegatesTo lists agent names this agent is allowed to delegate to.
	DelegatesTo []string

	// Role is a one-line description used by the orchestrator for routing.
	Role string

	// DelegateWhen describes conditions under which the orchestrator should
	// delegate to this agent.
	DelegateWhen string

	// DontDelegateWhen describes conditions under which the orchestrator should
	// NOT delegate to this agent.
	DontDelegateWhen string

	// Model is the provider/model string (e.g. "anthropic/claude-opus-4-6").
	// Empty means inherit from the orchestrator.
	Model string

	// ReasoningEffort overrides the reasoning effort for the agent's model.
	// Empty means use the model's default effort.
	ReasoningEffort string

	// Think enables thinking mode for Anthropic models that can reason but
	// expose no reasoning-effort levels. Nil means inherit.
	Think *bool

	// Tools is the allowed tools list. nil means all tools (unrestricted),
	// empty slice means no tools.
	Tools []string

	// Skills is the allowed skills list. nil means all skills (unrestricted),
	// empty slice means no skills.
	Skills []string

	// MCPs is the allowed MCP servers and tools. nil means all MCPs
	// (unrestricted), empty map means no MCPs. Map keys are server names;
	// nil values mean all tools from that server, non-nil values restrict
	// to specific tools.
	MCPs map[string][]string

	// ReachableMCPs is what the orchestrator is told about the agent's MCP
	// access: the configured servers it can use, mapped to its allowed tools
	// (nil for all). The coordinator resolves it from config; nil means
	// nothing is said, unlike MCPs, where nil means unrestricted.
	ReachableMCPs map[string][]string

	// RoutingHint is a short routing rule for the orchestrator's delegation
	// workflow (e.g. "Route deep reasoning to @oracle."). Empty means no
	// routing hint is emitted.
	RoutingHint string

	// BranchSummarizer marks an agent that summarizes abandoned
	// conversation branches. Such agents are offered when the user
	// rewinds, and are never delegation targets.
	BranchSummarizer bool

	// Source indicates where the agent was discovered from. Empty string
	// means embedded/builtin, "plugin:{name}" means from a plugin.
	Source string

	// Body is the full specialist system prompt (markdown body after the
	// frontmatter block).
	Body string
}

// agentFrontmatter is the YAML structure expected in agent .md files.
type agentFrontmatter struct {
	DelegatesTo      []string            `yaml:"delegates_to"`
	Role             string              `yaml:"role"`
	DelegateWhen     string              `yaml:"delegate_when"`
	DontDelegateWhen string              `yaml:"dont_delegate_when"`
	Model            string              `yaml:"model"`
	ReasoningEffort  string              `yaml:"reasoning_effort"`
	Think            *bool               `yaml:"think"`
	Tools            []string            `yaml:"tools"`
	Skills           []string            `yaml:"skills"`
	MCPs             map[string][]string `yaml:"mcps"`
	RoutingHint      string              `yaml:"routing_hint"`
	BranchSummarizer bool                `yaml:"branch_summarizer"`
}

// ParseAgentMD parses an agent description file with YAML frontmatter.
// The frontmatter must be delimited by "---" lines. The body is everything
// after the closing delimiter. If no frontmatter is present, the entire
// content is treated as the body.
func ParseAgentMD(name string, content []byte) (AgentMD, error) {
	agent := AgentMD{Name: name}

	// Look for frontmatter delimited by "---".
	const delim = "---"

	// Normalise line endings.
	text := string(bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n")))

	// Strip UTF-8 BOM if present.
	text = strings.TrimPrefix(text, "\ufeff")

	if !strings.HasPrefix(strings.TrimLeft(text, "\n"), delim) {
		// No frontmatter — entire content is body.
		agent.Body = text
		return agent, nil
	}

	// Advance past the first "---".
	rest := strings.TrimLeft(text, "\n")
	rest = rest[len(delim):]

	// Find the closing "---" line (tolerating trailing whitespace on the
	// delimiter line). Split on newlines; lines[0] is the content after the
	// opening "---" marker (usually empty), so the search starts at index 1.
	lines := strings.Split(rest, "\n")
	closingLine := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t") == delim {
			closingLine = i
			break
		}
	}
	if closingLine == -1 {
		// Malformed frontmatter — treat whole content as body.
		agent.Body = text
		return agent, nil
	}

	yamlContent := strings.Join(lines[1:closingLine], "\n")
	body := strings.Join(lines[closingLine+1:], "\n")

	var fm agentFrontmatter
	if err := yaml.Unmarshal([]byte(yamlContent), &fm); err != nil {
		return AgentMD{}, fmt.Errorf("parsing frontmatter for agent %q: %w", name, err)
	}

	agent.DelegatesTo = fm.DelegatesTo
	agent.Role = fm.Role
	agent.DelegateWhen = fm.DelegateWhen
	agent.DontDelegateWhen = fm.DontDelegateWhen
	agent.Model = fm.Model
	agent.BranchSummarizer = fm.BranchSummarizer
	agent.ReasoningEffort = fm.ReasoningEffort
	agent.Think = fm.Think
	agent.Tools = fm.Tools
	agent.Skills = fm.Skills
	agent.MCPs = fm.MCPs
	agent.RoutingHint = fm.RoutingHint
	agent.Body = body
	return agent, nil
}

// BuildAgentsBlock generates the <Agents> block for the orchestrator prompt.
// Each agent is listed with its routing metadata (role, delegate_when,
// dont_delegate_when) sourced from frontmatter. The body is NOT included here;
// it is used only for the specialist's own system prompt. The result is wrapped
// in <Agents> tags.
func BuildAgentsBlock(agents []AgentMD) string {
	var sb strings.Builder
	sb.WriteString("<Agents>\n\n")
	for _, a := range agents {
		sb.WriteString("@" + a.Name + "\n")
		if a.Role != "" {
			sb.WriteString("- Role: " + a.Role + "\n")
		}
		if a.DelegateWhen != "" {
			sb.WriteString("- Delegate when: " + a.DelegateWhen + "\n")
		}
		if a.DontDelegateWhen != "" {
			sb.WriteString("- Don't delegate when: " + a.DontDelegateWhen + "\n")
		}
		if a.ReachableMCPs != nil {
			sb.WriteString("- MCP servers: " + describeMCPs(a.ReachableMCPs) + "\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("</Agents>")
	return sb.String()
}

// describeMCPs lists the servers an agent can reach, naming the tools when
// it is limited to some of a server's tools, so the orchestrator doesn't
// delegate work that needs a server the agent can't use.
func describeMCPs(mcps map[string][]string) string {
	if len(mcps) == 0 {
		return "none"
	}
	servers := slices.Sorted(maps.Keys(mcps))
	for i, server := range servers {
		if serverTools := mcps[server]; len(serverTools) > 0 {
			servers[i] = server + " (only " + strings.Join(serverTools, ", ") + ")"
		}
	}
	return strings.Join(servers, ", ")
}

// BuildDelegationWorkflow generates the Route step of the orchestrator
// prompt's <workflow>: whether to delegate, the routing rules of the enabled
// agents, and how to hand work to them and check what comes back.
func BuildDelegationWorkflow(agents []AgentMD) string {
	names := make([]string, 0, len(agents))
	for _, a := range agents {
		names = append(names, "@"+a.Name)
	}

	var sb strings.Builder
	sb.WriteString("**Route**: Decide whether to handle the task directly or delegate it.\n")
	sb.WriteString("- Handle directly when the task is small, self-contained, or delegation overhead exceeds the work itself.\n")
	sb.WriteString("- Delegate when a specialist brings meaningful value (deeper reasoning, faster search, bounded implementation, adversarial review).\n")
	sb.WriteString("- Before delegating, verify the target agent is available.")
	if slices.ContainsFunc(agents, func(a AgentMD) bool { return a.ReachableMCPs != nil }) {
		sb.WriteString(" Check it can reach every MCP server the task needs (its MCP servers line in <Agents>); if it can't, pick an agent that can, or do that part yourself.")
	}
	if len(names) > 0 {
		sb.WriteString(" Available agents: " + strings.Join(names, ", ") + ".")
	}
	sb.WriteString("\n- Routing rules:\n")
	for _, a := range agents {
		if a.RoutingHint != "" {
			sb.WriteString("  - " + a.RoutingHint + "\n")
		}
	}
	sb.WriteString("  - Default: handle directly if no specialist is a clear fit.\n")
	sb.WriteString("- If multiple independent sub-tasks exist, fire them with multiple task calls in the same turn. All calls execute in parallel and results are returned together, so don't wait for one to finish before starting another.\n")
	sb.WriteString("- Give each specialist complete context and a clear spec so it can execute without follow-up. Do not delegate vague or half-formed tasks.\n")
	sb.WriteString("- Review delegated results for correctness and synthesise them into a coherent response. If a result is wrong or incomplete, fix it directly or re-delegate with a corrected spec.")
	return sb.String()
}

// ValidateDelegatesTo checks that all delegates_to references in the agents
// slice resolve to known agent names. It returns hard errors for references to
// agents that do not exist at all, and soft warnings for references to agents
// that exist but have been disabled.
func ValidateDelegatesTo(agents []AgentMD, disabledAgents []string) (errs []error, warnings []error) {
	// Build lookup sets.
	known := make(map[string]bool, len(agents))
	summarizers := make(map[string]bool)
	for _, a := range agents {
		known[a.Name] = true
		if a.BranchSummarizer {
			summarizers[a.Name] = true
		}
	}

	disabled := make(map[string]bool, len(disabledAgents))
	for _, d := range disabledAgents {
		disabled[d] = true
	}

	for _, a := range agents {
		for _, ref := range a.DelegatesTo {
			if summarizers[ref] {
				errs = append(errs, fmt.Errorf(
					"agent %q delegates_to branch summarizer %q",
					a.Name, ref,
				))
			} else if !known[ref] && !disabled[ref] {
				errs = append(errs, fmt.Errorf(
					"agent %q delegates_to unknown agent %q",
					a.Name, ref,
				))
			} else if disabled[ref] {
				warnings = append(warnings, fmt.Errorf(
					"agent %q delegates_to disabled agent %q",
					a.Name, ref,
				))
			}
		}
	}

	// Detect cycles in the delegates_to graph.
	// Build adjacency list.
	adj := make(map[string][]string, len(agents))
	for _, a := range agents {
		adj[a.Name] = a.DelegatesTo
	}

	// DFS cycle detection.
	const (
		white = 0 // unvisited
		gray  = 1 // in current path
		black = 2 // fully visited
	)
	color := make(map[string]int, len(agents))

	var dfs func(node string)
	dfs = func(node string) {
		color[node] = gray
		for _, neighbor := range adj[node] {
			if color[neighbor] == gray {
				// Found a cycle — this is a hard error since cycles could
				// cause infinite delegation loops at runtime.
				errs = append(errs, fmt.Errorf(
					"delegation cycle detected: agent %q delegates to %q which is in the current delegation chain",
					node, neighbor,
				))
				continue
			}
			if _, inGraph := adj[neighbor]; inGraph && color[neighbor] == white {
				dfs(neighbor)
			}
		}
		color[node] = black
	}

	for _, a := range agents {
		if color[a.Name] == white {
			dfs(a.Name)
		}
	}

	return errs, warnings
}
