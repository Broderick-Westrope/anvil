package tools

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/fsext"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/permission/segment"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

type BashParams struct {
	Description         string `json:"description,omitempty" description:"A brief description of what the command does, try to keep it under 30 characters or so"`
	Command             string `json:"command" description:"The command to execute"`
	WorkingDir          string `json:"working_dir,omitempty" description:"The working directory to execute the command in (defaults to current directory)"`
	RunInBackground     bool   `json:"run_in_background,omitempty" description:"Set to true (boolean) to run this command in the background. Use job_output to read the output later."`
	AutoBackgroundAfter int    `json:"auto_background_after,omitempty" description:"Seconds to wait before automatically moving the command to a background job"`
}

type BashPermissionsParams struct {
	Description         string `json:"description"`
	Command             string `json:"command"`
	WorkingDir          string `json:"working_dir"`
	RunInBackground     bool   `json:"run_in_background"`
	AutoBackgroundAfter int    `json:"auto_background_after"`
}

type BashResponseMetadata struct {
	StartTime        int64  `json:"start_time"`
	EndTime          int64  `json:"end_time"`
	Output           string `json:"output"`
	Description      string `json:"description"`
	WorkingDirectory string `json:"working_directory"`
	Background       bool   `json:"background,omitempty"`
	ShellID          string `json:"shell_id,omitempty"`
	// ExitCode and Interrupted say how a finished command ended. They are
	// zero for a command still running as a job. ExitCode is always
	// written, so a reader can tell a recorded zero from a result stored
	// before exit codes were.
	ExitCode    int  `json:"exit_code"`
	Interrupted bool `json:"interrupted,omitempty"`
}

const (
	BashToolName = "bash"

	DefaultAutoBackgroundAfter = 60 // Commands taking longer automatically become background jobs
	MaxAutoBackgroundAfter     = 600
	MaxOutputLength            = 30000
	BashNoOutput               = "no output"
)

//go:embed bash.md.tpl
var bashDescriptionTmpl []byte

var bashDescriptionTpl = template.Must(
	template.New("bashDescription").
		Parse(string(bashDescriptionTmpl)),
)

type bashDescriptionData struct {
	BannedCommands             string
	DefaultAutoBackgroundAfter int
	MaxAutoBackgroundAfter     int
	RgAvailable                bool
	// WakeOnJobEvents reports whether an idle session is woken when its
	// background jobs finish, so the agent can end its turn instead of
	// blocking on a long-running job such as a CI watcher.
	WakeOnJobEvents bool
}

// webFetchCommands are banned commands that the fetch and download tools
// replace, so blocking one names them.
var webFetchCommands = []string{"aria2c", "axel", "curl", "curlie", "http-prompt", "httpie", "wget", "xh"}

var bannedCommands = []string{
	// Network/Download tools
	"alias",
	"aria2c",
	"axel",
	"chrome",
	"curl",
	"curlie",
	"firefox",
	"http-prompt",
	"httpie",
	"links",
	"lynx",
	"nc",
	"safari",
	"scp",
	"ssh",
	"telnet",
	"w3m",
	"wget",
	"xh",

	// System administration
	"doas",
	"su",
	"sudo",

	// Package managers
	"apk",
	"apt",
	"apt-cache",
	"apt-get",
	"dnf",
	"dpkg",
	"emerge",
	"home-manager",
	"makepkg",
	"opkg",
	"pacman",
	"paru",
	"pkg",
	"pkg_add",
	"pkg_delete",
	"portage",
	"rpm",
	"yay",
	"yum",
	"zypper",

	// System modification
	"at",
	"batch",
	"chkconfig",
	"crontab",
	"fdisk",
	"mkfs",
	"mount",
	"parted",
	"service",
	"systemctl",
	"umount",

	// Network configuration
	"firewall-cmd",
	"ifconfig",
	"ip",
	"iptables",
	"netstat",
	"pfctl",
	"route",
	"ufw",
}

func bashDescription(wakeOnJobEvents bool) string {
	bannedCommandsStr := strings.Join(bannedCommands, ", ")
	var out bytes.Buffer
	if err := bashDescriptionTpl.Execute(&out, bashDescriptionData{
		BannedCommands:             bannedCommandsStr,
		DefaultAutoBackgroundAfter: DefaultAutoBackgroundAfter,
		MaxAutoBackgroundAfter:     MaxAutoBackgroundAfter,
		RgAvailable:                getRg() != "",
		WakeOnJobEvents:            wakeOnJobEvents,
	}); err != nil {
		// this should never happen.
		panic("failed to execute bash description template: " + err.Error())
	}
	return out.String()
}

func blockFuncs() []shell.BlockFunc {
	return []shell.BlockFunc{
		shell.CommandsBlocker(bannedCommands),

		// System package managers
		shell.ArgumentsBlocker("apk", []string{"add"}, nil),
		shell.ArgumentsBlocker("apt", []string{"install"}, nil),
		shell.ArgumentsBlocker("apt-get", []string{"install"}, nil),
		shell.ArgumentsBlocker("dnf", []string{"install"}, nil),
		shell.ArgumentsBlocker("pacman", nil, []string{"-S"}),
		shell.ArgumentsBlocker("pkg", []string{"install"}, nil),
		shell.ArgumentsBlocker("yum", []string{"install"}, nil),
		shell.ArgumentsBlocker("zypper", []string{"install"}, nil),

		// Language-specific package managers
		shell.ArgumentsBlocker("brew", []string{"install"}, nil),
		shell.ArgumentsBlocker("cargo", []string{"install"}, nil),
		shell.ArgumentsBlocker("gem", []string{"install"}, nil),
		shell.ArgumentsBlocker("go", []string{"install"}, nil),
		shell.ArgumentsBlocker("npm", []string{"install"}, []string{"--global"}),
		shell.ArgumentsBlocker("npm", []string{"install"}, []string{"-g"}),
		shell.ArgumentsBlocker("pip", []string{"install"}, []string{"--user"}),
		shell.ArgumentsBlocker("pip3", []string{"install"}, []string{"--user"}),
		shell.ArgumentsBlocker("pnpm", []string{"add"}, []string{"--global"}),
		shell.ArgumentsBlocker("pnpm", []string{"add"}, []string{"-g"}),
		shell.ArgumentsBlocker("yarn", []string{"global", "add"}, nil),

		// `go test -exec` can run arbitrary commands
		shell.ArgumentsBlocker("go", []string{"test"}, []string{"-exec"}),
	}
}

// blockedSegment returns the first segment of command that a block
// function rejects, so banned commands fail before a permission request.
func blockedSegment(command string) (string, bool) {
	blockers := blockFuncs()
	for _, seg := range segment.Split(command) {
		if segment.IsRedirect(seg) {
			continue
		}
		args := strings.Fields(seg)
		for _, block := range blockers {
			if block(args) {
				return seg, true
			}
		}
	}
	return "", false
}

// bashTool picks its description on every request, because whether job
// events wake an idle session is only known once the TUI starts, after
// the tool is built.
type bashTool struct {
	fantasy.AgentTool
	wakeOnJobEvents func() bool
	wakeDescription string
}

func (t *bashTool) Info() fantasy.ToolInfo {
	info := t.AgentTool.Info()
	if t.wakeOnJobEvents() {
		info.Description = t.wakeDescription
	}
	return info
}

// NewBashTool builds the bash tool. Output too long to return in full is
// spilled to a file under spillDir; see [TruncateOutput]. wakeOnJobEvents,
// when non-nil, reports whether finished background jobs wake an idle
// session; nil means they never do. herdrTab, when non-nil, names the
// Herdr tab of the client viewing a root session, "" when none does; a
// shell gets it as HERDR_TAB_ID unless its process has a tab of its own.
func NewBashTool(permissions permission.Service, workingDir, spillDir string, wakeOnJobEvents func() bool, herdrTab func(rootSessionID string) string) fantasy.AgentTool {
	tool := newBashTool(permissions, workingDir, spillDir, herdrTab)
	if wakeOnJobEvents == nil {
		return tool
	}
	return &bashTool{
		AgentTool:       tool,
		wakeOnJobEvents: wakeOnJobEvents,
		wakeDescription: bashDescription(true),
	}
}

func shellEnv(ctx context.Context, herdrTab func(rootSessionID string) string) []string {
	root := cmp.Or(shell.IsolatedEnvRoot(ctx), RootSessionOrCurrent(ctx))
	env := append(os.Environ(), "ANVIL_ROOT_SESSION_ID="+root)
	if _, own := os.LookupEnv("HERDR_TAB_ID"); !own && herdrTab != nil {
		if tab := herdrTab(root); tab != "" {
			env = append(env, "HERDR_TAB_ID="+tab)
		}
	}
	return shell.ScopeEnv(ctx, env)
}

func newBashTool(permissions permission.Service, workingDir, spillDir string, herdrTab func(rootSessionID string) string) fantasy.AgentTool {
	runner := bashRunner{permissions: permissions, workingDir: workingDir, spillDir: spillDir, herdrTab: herdrTab}
	return fantasy.NewAgentTool(BashToolName, bashDescription(false), runner.run)
}

// bashRunner runs a bash tool's commands. A runner with a quickTimeout is
// the chief's: it stops a command still running after quickTimeout
// instead of moving it to the background, and caps output at
// ChiefMaxOutputLength.
type bashRunner struct {
	permissions  permission.Service
	workingDir   string
	spillDir     string
	herdrTab     func(rootSessionID string) string
	quickTimeout time.Duration
}

// format renders a finished command's output. The chief's output is capped
// as a whole at ChiefMaxOutputLength, since it all stays in the chief's
// context; other output is capped per stream.
func (r bashRunner) format(stdout, stderr string, execErr error) string {
	if r.quickTimeout == 0 {
		return formatOutput(stdout, stderr, execErr, r.spillDir, MaxOutputLength)
	}
	return truncateOutput(formatOutput(stdout, stderr, execErr, r.spillDir, math.MaxInt), r.spillDir, ChiefMaxOutputLength)
}

func (r bashRunner) run(ctx context.Context, params BashParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
	if params.Command == "" {
		return fantasy.NewTextErrorResponse("missing command"), nil
	}

	if seg, blocked := blockedSegment(params.Command); blocked {
		msg := "command blocked: " + seg + " is not allowed"
		if slices.Contains(webFetchCommands, strings.Fields(seg)[0]) {
			msg += "; use the fetch or download tool instead"
		}
		return fantasy.NewTextErrorResponse(msg), nil
	}

	execWorkingDir := cmp.Or(params.WorkingDir, r.workingDir)

	sessionID := GetSessionFromContext(ctx)
	if sessionID == "" {
		return fantasy.ToolResponse{}, fmt.Errorf("session ID is required for executing shell command")
	}
	env := shellEnv(ctx, r.herdrTab)
	if !isSafeReadOnly(params.Command, runtime.GOOS) {
		denied, granted, err := requestPermission(ctx, r.permissions,
			permission.CreatePermissionRequest{
				SessionID:     sessionID,
				Path:          execWorkingDir,
				ToolCallID:    call.ID,
				ToolName:      BashToolName,
				Action:        "execute",
				Description:   fmt.Sprintf("Execute command: %s", params.Command),
				Params:        BashPermissionsParams(params),
				Input:         params.Command,
				InputSegments: segment.Split(params.Command),
			},
		)
		if !granted {
			return denied, err
		}
	}

	launch := newBashLaunch(params, r.spillDir)
	if r.quickTimeout > 0 {
		launch = newQuickLaunch(r.quickTimeout)
	}
	startTime := time.Now()

	// Start with detached context so it can survive if moved to background
	bgManager := shell.GetBackgroundShellManager()
	bgManager.Cleanup()
	bgShell, err := bgManager.StartWithEnv(context.Background(), execWorkingDir, blockFuncs(), params.Command, params.Description, env)
	if err != nil {
		return fantasy.ToolResponse{}, fmt.Errorf("%s: %w", launch.startErr, err)
	}

	err = launch.waitToHandOver(ctx, bgManager, bgShell)
	if err != nil {
		// The incoming context was cancelled before the command moved
		// to the background, so kill the shell and return the error.
		bgManager.Kill(bgShell.ID())
		return fantasy.ToolResponse{}, err
	}
	stdout, stderr, done, execErr := bgShell.GetOutput()

	// The chief's shell stops a command at its timeout and reports what it
	// printed, even when the kill outlasts its grace period.
	stopped := !done && r.quickTimeout > 0
	var stopNote string
	if stopped {
		stopNote = fmt.Sprintf("\nCommand stopped after %s: the chief's shell is for quick checks, so hand anything slower to a lead.", r.quickTimeout)
		if errors.Is(bgManager.Kill(bgShell.ID()), shell.ErrKillTimeout) {
			stopNote = fmt.Sprintf("\nCommand ran past %s and could not be stopped, so it may still be running. Hand anything slower to a lead.", r.quickTimeout)
		}
		stdout, stderr, _, _ = bgShell.GetOutput()
		execErr = nil
	}

	if done || stopped {
		// The command finished while we waited, so return its output
		// directly. Remove it from the background manager rather than
		// calling Kill(), which cancels the context and corrupts the
		// exit code.
		bgManager.Remove(bgShell.ID())

		interrupted := shell.IsInterrupt(execErr) || stopped
		exitCode := shell.ExitCode(execErr)
		if exitCode == 0 && !interrupted && execErr != nil {
			return fantasy.ToolResponse{}, fmt.Errorf("error executing command: %w", execErr)
		}

		stdout = r.format(stdout, stderr, execErr)
		stdout += stopNote

		metadata := BashResponseMetadata{
			StartTime:        startTime.UnixMilli(),
			EndTime:          time.Now().UnixMilli(),
			Output:           stdout,
			Description:      params.Description,
			Background:       params.RunInBackground,
			WorkingDirectory: bgShell.WorkingDir,
			ExitCode:         exitCode,
			Interrupted:      interrupted,
		}
		if stdout == "" {
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse(BashNoOutput), metadata), nil
		}
		stdout += fmt.Sprintf("\n\n<cwd>%s</cwd>", normalizeWorkingDir(bgShell.WorkingDir))
		return fantasy.WithResponseMetadata(fantasy.NewTextResponse(stdout), metadata), nil
	}

	// Still running - keep as background job
	jobID, err := bgManager.Publish(ctx, bgShell.ID(), shell.PublishOptions{SessionID: sessionID, Origin: launch.origin})
	if err != nil {
		_ = bgManager.Kill(bgShell.ID())
		return fantasy.ToolResponse{}, fmt.Errorf("publishing background job: %w", err)
	}
	metadata := BashResponseMetadata{
		StartTime:        startTime.UnixMilli(),
		EndTime:          time.Now().UnixMilli(),
		Description:      params.Description,
		WorkingDirectory: bgShell.WorkingDir,
		Background:       true,
		ShellID:          jobID,
	}
	response := launch.handover(jobID, time.Since(startTime), stdout, stderr)
	response += fallbackJobWarning(jobID)
	response += otherRunningJobsNote(bgManager, sessionID, jobID)
	return fantasy.WithResponseMetadata(fantasy.NewTextResponse(response), metadata), nil
}

// isSafeReadOnly reports whether command is a single read-only command
// that runs on goos without asking for permission.
func isSafeReadOnly(command, goos string) bool {
	words, ok := plainCall(command)
	if !ok {
		return false
	}
	entry, n, ok := safeEntry(words, goos)
	return ok && hasSafeArgs(entry, words[n:])
}

// bashLaunch is how a bash call waits on its command before handing it
// over as a job. An explicit background request waits briefly to catch
// fast failures; a foreground command waits up to its auto-background
// threshold. Both return the output directly if the command finished.
type bashLaunch struct {
	origin   shell.JobOrigin
	startErr string
	// wait returns once the call should stop waiting, or with ctx's
	// error if the call was cancelled first.
	wait func(ctx context.Context, bgShell *shell.BackgroundShell) error
	// handover renders the response for a command still running after
	// wait, which is now the job jobID.
	handover func(jobID string, elapsed time.Duration, stdout, stderr string) string
	// neverPublishes marks a launch whose command is stopped rather than
	// made a job, so it needs no restart hold.
	neverPublishes bool
}

func (l bashLaunch) waitToHandOver(ctx context.Context, mgr *shell.BackgroundShellManager, bgShell *shell.BackgroundShell) error {
	if err := l.wait(ctx, bgShell); err != nil {
		return err
	}
	if l.origin == shell.OriginExplicit || l.neverPublishes {
		return nil
	}
	return mgr.WaitOutRestart(ctx, bgShell)
}

func newBashLaunch(params BashParams, spillDir string) bashLaunch {
	if params.RunInBackground {
		return bashLaunch{
			origin:   shell.OriginExplicit,
			startErr: "error starting background shell",
			wait: func(context.Context, *shell.BackgroundShell) error {
				// Wait a short time to detect fast failures, such as blocked
				// commands and syntax errors.
				time.Sleep(1 * time.Second)
				return nil
			},
			handover: func(jobID string, _ time.Duration, _, _ string) string {
				return fmt.Sprintf("Background shell started with ID: %s\n\nUse job_output tool to view output or job_kill to terminate.", jobID)
			},
		}
	}
	autoBackgroundAfter := min(cmp.Or(params.AutoBackgroundAfter, DefaultAutoBackgroundAfter), MaxAutoBackgroundAfter)
	autoBackgroundThreshold := time.Duration(autoBackgroundAfter) * time.Second
	return bashLaunch{
		origin:   shell.OriginAuto,
		startErr: "error starting shell",
		wait: func(ctx context.Context, bgShell *shell.BackgroundShell) error {
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			timeout := time.After(autoBackgroundThreshold)
			for {
				select {
				case <-ticker.C:
					if bgShell.IsDone() {
						return nil
					}
				case <-timeout:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		},
		handover: func(jobID string, elapsed time.Duration, stdout, stderr string) string {
			return formatAutoBackgroundResponse(jobID, elapsed, joinOutput(stdout, stderr), spillDir)
		},
	}
}

// formatAutoBackgroundResponse renders the response for a command moved
// to the background after the auto-background threshold.
func formatAutoBackgroundResponse(jobID string, elapsed time.Duration, output, spillDir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Command is still running after %s and has been moved to the background as job %s.", shell.FormatRuntime(elapsed), jobID)
	if tail := shell.LastLines(output, 20); tail != "" {
		fmt.Fprintf(&b, "\n\nOutput so far (last 20 lines):\n%s", TruncateOutput(tail, spillDir))
	}
	b.WriteString("\n\nThe first job_output call returns all output from the start. Use job_output with wait=true (and pattern for readiness lines) to wait, or job_kill to stop it.")
	return b.String()
}

// fallbackJobWarning warns when a job could not be persisted.
func fallbackJobWarning(jobID string) string {
	if shell.IsFallbackID(jobID) {
		return "\n\n" + shell.FallbackWarning
	}
	return ""
}

func otherRunningJobsNote(bgManager *shell.BackgroundShellManager, sessionID, jobID string) string {
	others := otherRunningJobs(bgManager.ListBySession(sessionID), jobID)
	if note := FormatOtherRunningJobs(others, time.Now(), 10); note != "" {
		return "\n\nOther running jobs in this session: " + note
	}
	return ""
}

// formatOutput formats the output of a completed command with error handling.
func formatOutput(stdout, stderr string, execErr error, spillDir string, limit int) string {
	interrupted := shell.IsInterrupt(execErr)
	exitCode := shell.ExitCode(execErr)

	stdout = truncateOutput(stdout, spillDir, limit)
	stderr = truncateOutput(stderr, spillDir, limit)

	errorMessage := stderr
	if errorMessage == "" && execErr != nil {
		errorMessage = execErr.Error()
	}

	if interrupted {
		if errorMessage != "" {
			errorMessage += "\n"
		}
		errorMessage += "Command was aborted before completion"
	} else if exitCode != 0 {
		if errorMessage != "" {
			errorMessage += "\n"
		}
		errorMessage += fmt.Sprintf("Exit code %d", exitCode)
	}

	hasBothOutputs := stdout != "" && stderr != ""

	if hasBothOutputs {
		stdout += "\n"
	}

	if errorMessage != "" {
		stdout += "\n" + errorMessage
	}

	return stdout
}

// TruncateOutput keeps the head and tail of oversized tool output. The
// complete output is written to a file under spillDir (see
// [shell.SpillOutput]) and the truncation marker names it, so the agent can
// read back the omitted middle rather than losing it for good.
func TruncateOutput(content, spillDir string) string {
	return truncateOutput(content, spillDir, MaxOutputLength)
}

// truncateOutput is [TruncateOutput] with a limit of its own.
func truncateOutput(content, spillDir string, limit int) string {
	if ansi.StringWidth(content) <= limit {
		return content
	}

	halfLength := limit / 2
	start := ansi.Truncate(content, halfLength, "")
	end := ansi.TruncateLeft(content, ansi.StringWidth(content)-halfLength, "")

	truncatedLinesCount := max(strings.Count(content, "\n")-strings.Count(start, "\n")-strings.Count(end, "\n"), 0)
	marker := fmt.Sprintf("... [%d lines truncated] ...", truncatedLinesCount)
	if path, err := shell.SpillOutput(ansi.Strip(content), spillDir); err == nil {
		marker = fmt.Sprintf("... [%d lines truncated, full output: %s] ...", truncatedLinesCount, path)
	} else {
		slog.Debug("Could not spill tool output", "dir", spillDir, "error", err)
	}
	return fmt.Sprintf("%s\n\n%s\n\n%s", start, marker, end)
}

func normalizeWorkingDir(path string) string {
	if runtime.GOOS == "windows" {
		path = strings.ReplaceAll(path, fsext.WindowsWorkingDirDrive(), "")
	}
	return filepath.ToSlash(path)
}
