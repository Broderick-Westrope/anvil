package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

const (
	// ChiefCommandTimeout is how long the chief's shell lets a command run
	// before stopping it, so a slow command can't hold the chief from the
	// user.
	ChiefCommandTimeout = 30 * time.Second
	// ChiefMaxOutputLength caps a chief command's output, since every
	// result stays in the chief's long-lived context.
	ChiefMaxOutputLength = 8000
)

// ChiefBashParams are the chief's bash parameters: bash without the
// background options, which the chief's shell doesn't have.
type ChiefBashParams struct {
	Description string `json:"description,omitempty" description:"A brief description of what the command does, under 30 characters"`
	Command     string `json:"command" description:"The command to execute"`
	WorkingDir  string `json:"working_dir,omitempty" description:"The working directory to execute the command in (defaults to current directory)"`
}

// NewChiefBashTool builds the chief's bash tool: the same shell and
// permission rules as bash, but a command still running after
// ChiefCommandTimeout is stopped rather than moved to the background, and
// output is capped at ChiefMaxOutputLength.
func NewChiefBashTool(permissions permission.Service, workingDir, spillDir string, herdrTab func(rootSessionID string) string) fantasy.AgentTool {
	return newChiefBashTool(permissions, workingDir, spillDir, herdrTab, ChiefCommandTimeout)
}

func newChiefBashTool(permissions permission.Service, workingDir, spillDir string, herdrTab func(rootSessionID string) string, timeout time.Duration) fantasy.AgentTool {
	runner := bashRunner{permissions: permissions, workingDir: workingDir, spillDir: spillDir, herdrTab: herdrTab, quickTimeout: timeout}
	// Parallel, so several checks in one step take one timeout, not one
	// each: every command runs in a shell of its own.
	return fantasy.NewParallelAgentTool(BashToolName, chiefBashDescription(timeout),
		func(ctx context.Context, params ChiefBashParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return runner.run(ctx, BashParams{Description: params.Description, Command: params.Command, WorkingDir: params.WorkingDir}, call)
		})
}

func chiefBashDescription(timeout time.Duration) string {
	return fmt.Sprintf(`Run a quick shell command to answer a question, such as gh pr view, a gh api GET, git log or git status in a repo, ls or jq.

- Commands run under the user's permission rules and stop after %d seconds; there is no background mode.
- Output is capped at %d characters, the rest spilled to a file. Narrow the command (gh --jq, rg, head) rather than reading the spill.
- Each command runs in a fresh shell: set working_dir to run it in another directory, rather than cd or git -C.
- Blocked commands (%s) return an error.`,
		int(timeout.Seconds()), ChiefMaxOutputLength, strings.Join(bannedCommands, ", "))
}

// newQuickLaunch is the chief's launch: it waits up to timeout for the
// command to finish, and never hands it over as a job. Its explicit origin
// skips the restart hold, which only guards commands that may become jobs.
func newQuickLaunch(timeout time.Duration) bashLaunch {
	return bashLaunch{
		origin:   shell.OriginExplicit,
		startErr: "error starting shell",
		wait: func(ctx context.Context, bgShell *shell.BackgroundShell) error {
			waitCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if !bgShell.WaitContext(waitCtx) && ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		},
	}
}
