package agent

import (
	"context"
	"fmt"
	"strings"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	toolsmcp "github.com/Broderick-Westrope/anvil/internal/agent/tools/mcp"
	"github.com/Broderick-Westrope/anvil/internal/config"
)

// childAgentDepth matches a specialist delegated to by the orchestrator.
const childAgentDepth = 2

// childAgentCall runs a one-off agent in a new child session, outside any
// task call. Branch summaries run this way.
type childAgentCall struct {
	ParentSessionID string
	Agent           string
	Prompt          string
	Title           string
	// SessionID is the ID of the child session to create.
	SessionID string
	// Tools, when non-nil, is the exact tool set. An unknown name or one
	// the agent can't use is an error, never a fallback to the full set.
	Tools []string
}

// runChildAgent runs sub, built for call, in a new child session and
// returns its final text.
func (c *coordinator) runChildAgent(ctx context.Context, call childAgentCall, sub SessionAgent) (string, error) {
	// The parent is the user's session, which hooks and bash key on.
	ctx = context.WithValue(ctx, tools.RootSessionIDContextKey, call.ParentSessionID)
	var text string
	_, err := c.inChildSession(ctx, childSession{
		ID: call.SessionID, ParentID: call.ParentSessionID, Title: call.Title,
	}, func(ctx context.Context, sessionID string) error {
		run, err := c.subAgentCall(ctx, sub, sessionID, call.Prompt)
		if err != nil {
			return err
		}
		run.Await = true
		result, err := sub.Run(ctx, run)
		if err != nil {
			return err
		}
		text = subAgentOutput(result)
		return nil
	})
	return text, err
}

// buildChildAgent builds an agent whose tools are restricted to call.Tools
// when set. It doesn't cache it; a caller that does must key the cache on
// the restriction.
func (c *coordinator) buildChildAgent(ctx context.Context, call childAgentCall, agentCfg config.Agent) (SessionAgent, error) {
	// MCP servers register their tools during initialisation; listing tools
	// before it finishes would snapshot an incomplete set.
	if err := toolsmcp.WaitForInit(ctx); err != nil {
		return nil, fmt.Errorf("wait for MCP initialization: %w", err)
	}
	available, listing, err := c.buildTools(ctx, agentCfg, childAgentDepth)
	if err != nil {
		return nil, err
	}
	agentTools := available
	if call.Tools != nil {
		byName := make(map[string]fantasy.AgentTool, len(available))
		for _, t := range available {
			byName[t.Info().Name] = t
		}
		agentTools = make([]fantasy.AgentTool, 0, len(call.Tools))
		var unknown []string
		for _, name := range call.Tools {
			t, ok := byName[name]
			if !ok {
				unknown = append(unknown, name)
				continue
			}
			agentTools = append(agentTools, t)
		}
		if len(unknown) > 0 {
			return nil, fmt.Errorf("agent %q can't use tools: %s", call.Agent, strings.Join(unknown, ", "))
		}
	}

	sub, err := c.buildAgent(ctx, call.Agent, agentCfg, childAgentDepth, true)
	if err != nil {
		return nil, err
	}
	sub.SetTools(agentTools)
	sub.SetMCPListing(listing)
	return sub, nil
}
