package reload

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
)

const (
	preflightTimeout   = 20 * time.Second
	maxPreflightStderr = 500
)

// ErrGoRun reports that the running binary was built by `go run`, so there
// is no stable binary on disk to reload.
var ErrGoRun = errors.New("anvil is running under `go run`; build or install it to reload")

// Options describe how the replacement process should start.
type Options struct {
	SessionID string
	WorkDir   string
	DataDir   string
	Debug     bool
	Yolo      config.YoloLevel
	// Chief restarts the chief window, which re-takes the lease.
	Chief bool
}

// Args returns the command-line arguments, excluding the program name, that
// resume o in a fresh process.
func Args(o Options) []string {
	var args []string
	switch {
	case o.Chief:
		// --chief opens the marked chief in its own working directory.
		args = append(args, "--chief")
	case o.SessionID != "":
		args = append(args, "--session", o.SessionID, "--there")
	default:
		args = append(args, "--cwd", o.WorkDir)
	}
	if o.DataDir != "" {
		args = append(args, "--data-dir", o.DataDir)
	}
	if o.Debug {
		args = append(args, "--debug")
	}
	// Mirrors config.ParseYoloLevel: a bare --yolo means "true". Off is
	// passed explicitly so a yolo default in config can't override it.
	switch o.Yolo {
	case config.YoloOff:
		args = append(args, "--yolo=false")
	case config.YoloStandard:
		args = append(args, "--yolo")
	case config.YoloFull:
		args = append(args, "--yolo=full")
	}
	return args
}

// ShellQuote joins args into a string a POSIX shell parses back into the
// same arguments.
func ShellQuote(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuoteArg(a)
	}
	return strings.Join(quoted, " ")
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !isShellSafe(r) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func isShellSafe(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return strings.ContainsRune("-_./=:,@+%", r)
}

// Executable returns the path of the anvil binary to reload, which is the
// running executable's path as it is now on disk.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	// Linux reports a replaced binary as "<path> (deleted)"; the new binary
	// lives at the original path.
	exe = strings.TrimSuffix(exe, " (deleted)")
	if _, err := os.Stat(exe); err != nil {
		return "", err
	}
	if isGoRunPath(exe, goBuildRoots()) {
		return "", ErrGoRun
	}
	return exe, nil
}

// goBuildRoots returns the directories under which `go run` places its
// temporary binaries.
func goBuildRoots() []string {
	var roots []string
	if d := os.Getenv("GOTMPDIR"); d != "" {
		roots = append(roots, d)
	}
	roots = append(roots, os.TempDir())
	if d, err := os.UserCacheDir(); err == nil {
		roots = append(roots, filepath.Join(d, "go-build"))
	}
	return roots
}

// isGoRunPath reports whether exe sits under one of roots in a path element
// starting with "go-build", as `go run` binaries do. Each root is compared
// both as given and with symlinks resolved.
func isGoRunPath(exe string, roots []string) bool {
	candidates := []string{filepath.Clean(exe)}
	if r, err := filepath.EvalSymlinks(exe); err == nil && r != candidates[0] {
		candidates = append(candidates, r)
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		rootForms := []string{filepath.Clean(root)}
		if r, err := filepath.EvalSymlinks(root); err == nil && r != rootForms[0] {
			rootForms = append(rootForms, r)
		}
		for _, c := range candidates {
			for _, rf := range rootForms {
				if underGoBuild(c, rf) {
					return true
				}
			}
		}
	}
	return false
}

func underGoBuild(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if filepath.Base(root) == "go-build" {
		return true
	}
	for _, elem := range strings.Split(filepath.Dir(rel), string(filepath.Separator)) {
		if strings.HasPrefix(elem, "go-build") {
			return true
		}
	}
	return false
}

// Preflight runs `<exe> preflight` against workDir and dataDir with the
// startup environment and returns the version the binary reports.
func Preflight(ctx context.Context, exe, workDir, dataDir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()

	args := []string{"preflight", "--cwd", workDir}
	if dataDir != "" {
		args = append(args, "--data-dir", dataDir)
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = workDir
	cmd.Env = StartupEnv()
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w after %s", ctx.Err(), preflightTimeout)
		}
		// Collapse the padding fang adds around errors so the limit is
		// spent on the message.
		if msg := truncate(strings.Join(strings.Fields(stderr.String()), " "), maxPreflightStderr); msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}

	line, _, _ := bufio.NewReader(&stdout).ReadLine()
	return strings.TrimSpace(string(line)), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ErrCantHost reports a binary that can't take over a process's turns: a
// build from before hosts, which has no `serve --check`, can't run as a
// host or read the prompts and resume markers a drain leaves.
var ErrCantHost = errors.New("the new binary can't take over this process's turns")

// CheckHost runs `<exe> serve --check`, which only builds that host and
// carry a restart's state across it pass, printing their carry format;
// older ones reject the command or the flag. A target whose carry format
// is missing or older than format would misread what this build's drain
// leaves, so it's refused too.
func CheckHost(ctx context.Context, exe string, format int) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "serve", "--check")
	cmd.Env = StartupEnv()
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := truncate(strings.Join(strings.Fields(stderr.String()), " "), maxPreflightStderr); msg != "" {
			return fmt.Errorf("%w: %w: %s", ErrCantHost, err, msg)
		}
		return fmt.Errorf("%w: %w", ErrCantHost, err)
	}
	line, _, _ := bufio.NewReader(&stdout).ReadLine()
	got, err := strconv.Atoi(strings.TrimSpace(string(line)))
	if err != nil {
		return fmt.Errorf("%w: it reports no carry format", ErrCantHost)
	}
	if got < format {
		return fmt.Errorf("%w: it has carry format %d, older than this build's %d", ErrCantHost, got, format)
	}
	return nil
}
