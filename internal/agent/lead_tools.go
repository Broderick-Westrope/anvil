package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

const (
	LeadListToolName = "lead_list"
)

const (
	leadListDescription = "List your leads without interrupting them: each one's handle, title, the command it was started on, its state (working, error, done, waiting on its own background jobs, which wake it when they end, interrupted or idle) and how long it has been in it, and its open or proposed questions, and your own open asks. Closed leads are left out unless include_closed is set."
)

type leadListParams struct {
	IncludeClosed bool `json:"include_closed,omitempty" description:"Also list closed leads"`
}

// leadTools are the chief's tools for reading and closing its leads, for
// agentName at depth.
func (c *coordinator) leadTools(agentName string, depth int) []fantasy.AgentTool {
	if !c.isChief(agentName, depth) {
		return nil
	}
	return []fantasy.AgentTool{c.leadListTool(), c.sessionSearchTool(), c.sessionReadTool(), c.leadCloseTool()}
}

func (c *coordinator) leadListTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(LeadListToolName, leadListDescription,
		func(ctx context.Context, params leadListParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			chiefID := tools.GetSessionFromContext(ctx)
			leads, err := c.sessions.ChiefLeads(ctx, chiefID, params.IncludeClosed)
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			asks, err := c.sessions.ListChiefAsks(ctx, chiefID)
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			now := time.Now().UnixMilli()
			var b strings.Builder
			if len(asks) > 0 {
				b.WriteString("Your open asks:\n")
				for _, q := range asks {
					age := (time.Duration(max(now-q.CreatedAt, 0)) * time.Millisecond).Truncate(time.Minute)
					fmt.Fprintf(&b, "  q%d %s for %s: %s\n", q.ID, q.State, age, firstLine(q.Body))
					if q.Proposal != "" {
						fmt.Fprintf(&b, "    you proposed: %s\n", firstLine(q.Proposal))
					}
				}
				b.WriteString("\n")
			}
			if len(leads) == 0 {
				b.WriteString("No open leads.")
				return fantasy.NewTextResponse(b.String()), nil
			}
			for _, lead := range leads {
				lead.WaitingOn = LeadWaitingOn(lead.SessionID)
				state, since := lead.State(c.SubagentRunning(lead.SessionID), c.CallOwnedElsewhere)
				shown := string(state)
				if state == session.LeadWaiting {
					shown += " on " + lead.WaitingOn
				}
				fmt.Fprintf(&b, "- %s (%s): %s for %s\n", lead.Handle, leadLabel(lead), shown, (time.Duration(max(now-since, 0)) * time.Millisecond).Truncate(time.Second))
				for _, q := range lead.Questions {
					fmt.Fprintf(&b, "  q%d %s: %s\n", q.ID, q.State, firstLine(q.Body))
				}
			}
			return fantasy.NewTextResponse(b.String()), nil
		})
}

// leadLabel is a lead's quoted title, then the command it was started on,
// if any, and whether that command is interactive.
func leadLabel(lead session.ChiefLead) string {
	label := fmt.Sprintf("%q", lead.Title)
	if lead.Command == "" {
		return label
	}
	label += ", /" + strings.TrimSpace(lead.Command+" "+lead.Arguments)
	if lead.Interactive {
		label += ", interactive"
	}
	return label
}

// CallOwnedElsewhere implements Coordinator.
func (c *coordinator) CallOwnedElsewhere(instanceID string, pid int, token int64) bool {
	return instanceID != c.instanceID &&
		!jobstore.InstanceDead(instanceID, pid, token, jobstore.HeartbeatUnknown, c.instanceID)
}

// firstLine is s's first non-blank line, cut to 200 bytes.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if cut := cutBytes(line, 200); cut != line {
		return cut + "..."
	}
	return line
}
