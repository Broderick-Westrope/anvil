package agent

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/plugin"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

//go:embed templates/chief_task_tool.md
var chiefTaskToolDescription string

// chiefTaskParams are the chief's task tool parameters. The chief starts
// only leads, always in the background, so it has no subagent_type, model
// or run_in_background; it can start a lead on a command instead.
type chiefTaskParams struct {
	Prompt      string   `json:"prompt" description:"The lead's brief. When resuming, the follow-up message for it"`
	Description string   `json:"description" description:"A 3-4 word phrase naming the work; it becomes the lead's name and handle"`
	Label       string   `json:"label,omitempty" description:"One line telling the user what the lead is doing and why, shown beside it in his list of leads. Required for a new lead"`
	Command     string   `json:"command,omitempty" description:"A command from <available_commands>, without the slash, to start the lead on after your brief. New leads only"`
	Arguments   string   `json:"arguments,omitempty" description:"The command's arguments, as the user would type them after its name"`
	Skills      []string `json:"skills,omitempty" description:"Skills to send with the command, besides the ones it preloads"`
	Resume      string   `json:"resume,omitempty" description:"The subagent_id of a lead you started earlier. Continues it with its history instead of starting a new one"`
}

// leadCommandFraming follows the chief's brief in the first message of a
// lead started on a command.
const leadCommandFraming = "The chief started you on the user's behalf with the command below. Where it says to ask, confirm with or hand over to the user, use `ask_chief`."

const errLabelRequired = "label is required when starting a lead"

// errCommandWithResume refuses a command sent to an existing lead.
const errCommandWithResume = "a new command is a new task; start a new lead"

// runChiefTask maps the chief's task calls onto run, expanding a command
// into the new lead's first message.
func (c *coordinator) runChiefTask(run func(context.Context, taskRequest, fantasy.ToolCall) (fantasy.ToolResponse, error)) func(context.Context, chiefTaskParams, fantasy.ToolCall) (fantasy.ToolResponse, error) {
	return func(ctx context.Context, params chiefTaskParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
		req := taskRequest{TaskParams: TaskParams{
			Prompt: params.Prompt, Description: params.Description, Resume: params.Resume, RunInBackground: true,
		}}
		if params.Resume == "" {
			if strings.TrimSpace(params.Label) == "" {
				return fantasy.NewTextErrorResponse(errLabelRequired), nil
			}
			req.SubagentType = config.AgentLead
			req.lead.Label = strings.TrimSpace(params.Label)
		}
		if params.Command == "" {
			return run(ctx, req, call)
		}
		if params.Resume != "" {
			return fantasy.NewTextErrorResponse(errCommandWithResume), nil
		}
		if params.Prompt == "" {
			return fantasy.NewTextErrorResponse("prompt is required"), nil
		}
		cmd, refusal := c.startableCommand(strings.TrimPrefix(params.Command, "/"))
		if refusal != "" {
			return fantasy.NewTextErrorResponse(refusal), nil
		}
		for _, name := range params.Skills {
			if c.ActiveSkillByName(name) == nil {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("unknown skill %q", name)), nil
			}
			if !slices.Contains(cmd.Skills, name) {
				cmd.Skills = append(slices.Clip(cmd.Skills), name)
			}
		}
		expansion := commands.Expand(cmd, params.Arguments, nil, c.ActiveSkillByName)
		req.Prompt = params.Prompt + "\n\n" + leadCommandFraming + "\n\n" + expansion.Message()
		req.lead = session.Lead{
			Label: req.lead.Label, Command: cmd.SlashName(), Arguments: params.Arguments, Location: cmd.Location, Interactive: cmd.Interactive,
		}
		return run(ctx, req, call)
	}
}

// startableCommand returns the command a lead can be started on by name,
// matched as the TUI matches a typed one, or says why there is none.
func (c *coordinator) startableCommand(name string) (commands.CustomCommand, string) {
	c.orchestratorMu.RLock()
	cmds := c.commands
	c.orchestratorMu.RUnlock()
	cmd, ok := findCommand(cmds, name)
	if !ok && !slices.Contains(commands.BuiltinNames, name) {
		return cmd, unknownCommand(cmds, name)
	}
	if !ok {
		cmd.DisplayName = name
	}
	return cmd, startable(cmd)
}

// startable says why a lead can't be started on cmd, or returns "".
func startable(cmd commands.CustomCommand) string {
	name := cmd.SlashName()
	switch {
	case slices.Contains(commands.BuiltinNames, name):
		return fmt.Sprintf("/%s is an Anvil built-in, not a command", name)
	case cmd.UserOnly:
		return fmt.Sprintf("/%s is user-only: the user runs it himself, in an ordinary Anvil window", name)
	case cmd.ChiefFollow:
		return fmt.Sprintf("the chief follows /%s itself; it doesn't start a lead", name)
	case len(cmd.Problems) > 0:
		return fmt.Sprintf("/%s can't run: %s", name, strings.Join(cmd.Problems, "; "))
	case len(cmd.Arguments) > 0:
		var placeholders []string
		for _, arg := range cmd.Arguments {
			placeholders = append(placeholders, "$"+arg.ID)
		}
		return fmt.Sprintf("/%s has placeholders only the user can fill (%s); brief a lead without the command instead", name, strings.Join(placeholders, ", "))
	}
	return ""
}

// findCommand finds the command whose SlashName is name.
func findCommand(cmds []commands.CustomCommand, name string) (commands.CustomCommand, bool) {
	i := slices.IndexFunc(cmds, func(cmd commands.CustomCommand) bool { return cmd.SlashName() == name })
	if i < 0 {
		return commands.CustomCommand{}, false
	}
	return cmds[i], true
}

// maxCloseMatches bounds the names an unknown command's refusal suggests.
const maxCloseMatches = 3

// unknownCommand refuses name, which isn't a command, suggesting the
// commands whose names are close to it.
func unknownCommand(cmds []commands.CustomCommand, name string) string {
	var matches []string
	for _, cmd := range cmds {
		if candidate := cmd.SlashName(); nameDistance(name, candidate) <= 2 || strings.Contains(candidate, name) || strings.Contains(name, candidate) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 0 {
		return fmt.Sprintf("unknown command %q; the commands are in <available_commands>", name)
	}
	slices.Sort(matches)
	return fmt.Sprintf("unknown command %q; close matches: %s", name, strings.Join(matches[:min(len(matches), maxCloseMatches)], ", "))
}

// nameDistance is the Levenshtein distance between a and b.
func nameDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// loadChiefCommands loads the commands as the TUI does, so their names
// match, in chief mode only: no other agent starts leads on them.
func (c *coordinator) loadChiefCommands(plugins []*plugin.Plugin) []commands.CustomCommand {
	if !c.chiefMode() {
		return nil
	}
	cmds, err := commands.LoadAllCommands(c.cfg.Config(), plugins)
	if err != nil {
		slog.Warn("Failed to load commands for the chief", "error", err)
	}
	return cmds
}

// availableCommandsBlock lists, sorted by name, the commands in cmds the
// chief can start a lead on, or is "" when there are none. Commands the
// chief follows itself are left out with those it can't start. withPaths
// lists them for leads, which read commands by path: each line gains its
// COMMAND.md, and interactive commands are left out, since only a lead
// started on one has its questions marked for the user.
func availableCommandsBlock(cmds []commands.CustomCommand, withPaths bool) string {
	var lines []string
	for _, cmd := range cmds {
		if startable(cmd) != "" || (withPaths && cmd.Interactive) {
			continue
		}
		line := "- " + cmd.SlashName()
		if cmd.ArgumentHint != "" {
			line += " " + cmd.ArgumentHint
		}
		if cmd.Description != "" {
			line += ": " + cmd.Description
		}
		if withPaths {
			line += " (" + cmd.Location + ")"
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	slices.Sort(lines)
	return "<available_commands>\n" + strings.Join(lines, "\n") + "\n</available_commands>"
}

// leadStartedOn names the command the lead in sessionID was started on,
// with its arguments and COMMAND.md, so a compacted lead can re-read it. It
// is "" for a lead started on a brief.
func (c *coordinator) leadStartedOn(ctx context.Context, sessionID string) string {
	lead, ok, err := c.sessions.GetLead(ctx, sessionID)
	if err != nil {
		slog.Warn("Failed to look up a lead's command for its summary", "session", sessionID, "error", err)
	}
	if !ok || lead.Command == "" {
		return ""
	}
	line := "Started on /" + lead.Command
	if lead.Arguments != "" {
		line += " " + lead.Arguments
	}
	return line + " (" + lead.Location + ")"
}
