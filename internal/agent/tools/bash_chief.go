package tools

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"text/template"
	"time"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/charmbracelet/x/ansi"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// chiefCommandTimeout is how long the chief's shell lets a command run
	// before stopping it, so a slow command can't hold the chief from the
	// user.
	chiefCommandTimeout = 30 * time.Second
	// chiefMaxOutputLength caps a chief command's output in characters,
	// since every result stays in the chief's long-lived context.
	chiefMaxOutputLength = 8000
)

//go:embed bash_chief.md.tpl
var chiefBashDescriptionTmpl string

var chiefBashDescriptionTpl = template.Must(template.New("chiefBashDescription").Parse(chiefBashDescriptionTmpl))

type chiefBashDescriptionData struct {
	TimeoutSeconds int
	MaxOutput      int
}

type chiefBashParams struct {
	Description string `json:"description,omitempty" description:"A brief description of what the command does, under 30 characters"`
	Command     string `json:"command" description:"The command to execute"`
	WorkingDir  string `json:"working_dir,omitempty" description:"The working directory to execute the command in (defaults to current directory)"`
}

// NewChiefBashTool builds the chief's bash tool: the same shell and
// permission rules as bash, but a command still running after 30 seconds
// is stopped rather than moved to the background, a command that
// backgrounds itself is refused, and output is capped at 8,000 characters.
func NewChiefBashTool(permissions permission.Service, workingDir, spillDir string, herdrTab func(rootSessionID string) string) fantasy.AgentTool {
	return newChiefBashTool(permissions, workingDir, spillDir, herdrTab, chiefCommandTimeout)
}

func newChiefBashTool(permissions permission.Service, workingDir, spillDir string, herdrTab func(rootSessionID string) string, timeout time.Duration) fantasy.AgentTool {
	runner := bashRunner{
		permissions: permissions, workingDir: workingDir, spillDir: spillDir, herdrTab: herdrTab,
		launch: func(BashParams) bashLaunch { return newChiefLaunch(timeout) },
	}
	return fantasy.NewParallelAgentTool(BashToolName, chiefBashDescription(timeout),
		func(ctx context.Context, params chiefBashParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if backgrounds(params.Command) {
				return fantasy.NewTextErrorResponse("command refused: the chief's shell has no background mode, so drop the & or hand long-running work to a lead"), nil
			}
			return runner.run(ctx, BashParams{Description: params.Description, Command: params.Command, WorkingDir: params.WorkingDir}, call)
		})
}

func chiefBashDescription(timeout time.Duration) string {
	var out bytes.Buffer
	err := chiefBashDescriptionTpl.Execute(&out, chiefBashDescriptionData{
		TimeoutSeconds: int(timeout.Seconds()),
		MaxOutput:      chiefMaxOutputLength,
	})
	if err != nil {
		panic("execute chief bash description template: " + err.Error())
	}
	return out.String()
}

// backgrounds reports whether command backgrounds anything with &, which
// would outlive the chief's timeout untracked. It reads the syntax only, so
// eval, bash -c and nohup get past it; it catches the habit, not a
// determined command. A command that doesn't parse is left for the shell
// to reject.
func backgrounds(command string) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if stmt, ok := node.(*syntax.Stmt); ok && stmt.Background {
			found = true
		}
		return !found
	})
	return found
}

func newChiefLaunch(timeout time.Duration) bashLaunch {
	return bashLaunch{
		stopAfter: timeout,
		stopNote:  func(killErr error) string { return chiefStopNote(timeout, killErr) },
		capOutput: capChiefOutput,
		startErr:  "error starting shell",
		wait: func(ctx context.Context, bgShell *shell.BackgroundShell) error {
			waitCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			bgShell.WaitContext(waitCtx)
			return ctx.Err()
		},
	}
}

// capChiefOutput keeps the head and tail of output past
// chiefMaxOutputLength characters, newlines included, and drops ANSI
// styling, which only costs the chief context. The whole output is spilled
// to a file the marker names, as [TruncateOutput] does.
func capChiefOutput(output, spillDir string) string {
	plain := []rune(ansi.Strip(output))
	if len(plain) <= chiefMaxOutputLength {
		return string(plain)
	}
	half := chiefMaxOutputLength / 2
	head := string(plain[:half])
	tail := string(plain[len(plain)-half:])
	omitted := strings.Count(string(plain[half:len(plain)-half]), "\n")
	marker := fmt.Sprintf("... [%d lines truncated] ...", omitted)
	path, err := shell.SpillOutput(string(plain), spillDir)
	if err == nil {
		marker = fmt.Sprintf("... [%d lines truncated, full output: %s] ...", omitted, path)
	} else {
		slog.Debug("Could not spill tool output", "dir", spillDir, "error", err)
	}
	return fmt.Sprintf("%s\n\n%s\n\n%s", head, marker, tail)
}

func chiefStopNote(timeout time.Duration, killErr error) string {
	if errors.Is(killErr, shell.ErrKillTimeout) {
		return fmt.Sprintf("\nCommand ran past %s and could not be stopped, so it may still be running. Hand anything slower to a lead.", timeout)
	}
	return fmt.Sprintf("\nCommand stopped after %s: the chief's shell is for quick checks, so hand anything slower to a lead.", timeout)
}
