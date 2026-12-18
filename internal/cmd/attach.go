package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	anvillog "github.com/Broderick-Westrope/anvil/internal/log"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/spf13/cobra"
)

var attachCmd = &cobra.Command{
	Use:   "attach",
	Short: "Run the TUI attached to a running Anvil host, picked by pid or directory",
	Long: `Run the TUI against a running Anvil host over the anvil serve contract. A bare
anvil already attaches to its directory's host and starts one when needed;
attach never starts one, and reaches the host with --pid, or else the host
anvil api would pick. The host does the work; this TUI shows it and sends
what you type, and several attached TUIs can share one host.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		pid, _ := cmd.Flags().GetInt("pid")
		attachAny, _ := cmd.Flags().GetBool("attach-any")
		sessionID, _ := cmd.Flags().GetString("session")
		debug, _ := cmd.Flags().GetBool("debug")
		dataDir := absDataDir(cmd)

		cwd, err := ResolveCwd(cmd)
		if err != nil {
			return err
		}
		ep, err := apiclient.Discover(config.GlobalDataDir(), pid, cwd)
		if err != nil {
			return err
		}
		if ep.BuildID != version.BuildID() && !attachAny {
			return fmt.Errorf("host %d runs a different build (%s, this is %s); pass --attach-any to attach anyway", ep.PID, ep.BuildID, version.BuildID())
		}
		return runAttached(cmd, ep, attachedRun{sessionID: sessionID, dataDir: dataDir, debug: debug})
	},
}

// attachedRun says what an attached TUI opens.
type attachedRun struct {
	sessionID    string
	continueLast bool
	dataDir      string
	debug        bool
	// locate, when set, finds the host again when the stream ends;
	// without it the client reconnects to the same socket.
	locate func(ctx context.Context) (string, error)
}

// runAttached runs the TUI as a client of the instance at ep, from the
// instance's directory, since the file picker and completions read the
// process's own.
func runAttached(cmd *cobra.Command, ep api.Endpoint, run attachedRun) error {
	debug.SetGCPercent(attachedGCPercent)
	// Before an install can replace the file, so /reload-instance can tell
	// whether the binary on disk changed.
	version.PinExecutable()
	ctx := cmd.Context()
	if err := os.Chdir(ep.WorkingDir); err != nil {
		return fmt.Errorf("change to the host's directory: %w", err)
	}
	store, err := config.Init(ep.WorkingDir, run.dataDir, run.debug)
	if err != nil {
		return err
	}
	anvillog.Setup(filepath.Join(store.Config().Options.ProjectDirectory, "logs", "anvil-attach.log"), run.debug)

	client := apiclient.New(ep.Socket, apiclient.NewID("tui"))
	ws, err := remote.Attach(ctx, client, store)
	if err != nil {
		return err
	}
	ws.SetLocator(run.locate)
	modes := newHostModes(ctx, client, ws)
	if err := applyYoloFlag(cmd, modes); err != nil {
		return err
	}
	sessionID := run.sessionID
	if sessionID != "" {
		sess, err := resolveWorkspaceSessionID(ctx, ws, sessionID)
		if err != nil {
			return err
		}
		sessionID = sess.ID
	}

	model := ui.New(common.DefaultCommon(ws), sessionID, run.continueLast)
	win := openWindow(model, false)
	defer win.close()
	restoreStartupHandoff(sessionID, modes, model, submitParkedToHost(ctx, client, ws.ActiveSkillByName))

	// No closed composer report on the way out: the host would read it as
	// navigating away, while the stream ending is this client leaving.
	envWarning := hosts.EnvWarning(ep, os.Environ())
	finalModel, err := win.run(ctx, model, func(program *tea.Program) {
		go func() { _ = ws.Stream(context.Background(), hostNotices(program.Send)) }()
		if envWarning != "" {
			go program.Send(util.InfoMsg{Type: util.InfoTypeWarn, Msg: envWarning, TTL: connectionNoticeTTL})
		}
	})
	if err != nil {
		return err
	}
	cleanExit := win.exitedCleanly(ctx)
	finalUI, ok := finalModel.(*ui.UI)
	if !ok {
		return nil
	}
	if req := finalUI.ReloadRequest(); req != nil && cleanExit {
		return reloadAttached(cmd, req, win, ws.WorkingDir(), run)
	}
	chief := slices.Contains(ep.ChiefSessionIDs, finalUI.SessionID())
	printResumeHint(cmd.OutOrStdout(), finalUI.SessionID(), finalUI.SessionTitle(), chief, time.Now())
	return nil
}

// reloadAttached replaces this client with req.Exe, carrying its draft,
// once its own binary changed. The host restarts itself through
// instance.reload, so the new client attaches to it after its exec.
func reloadAttached(cmd *cobra.Command, req *ui.ReloadRequest, win *window, workDir string, run attachedRun) error {
	path, err := draftOnlyHandoff(reload.Dir(config.GlobalDataDir()), req.HandoffPath)
	if err != nil {
		printResumeHint(cmd.OutOrStdout(), req.SessionID, "", false, time.Now())
		return err
	}
	req.HandoffPath = path
	return finishReload(req, reloadDeps{
		out:     cmd.OutOrStdout(),
		tracker: win.tracker,
		cleanup: win.herdr.Close,
		exec:    execAnvil,
		workDir: workDir,
		dataDir: run.dataDir,
		debug:   run.debug,
		now:     time.Now,
	})
}

func init() {
	attachCmd.Flags().Int("pid", 0, "Process ID of the host")
	attachCmd.Flags().Bool("attach-any", false, "Attach even when the host runs a different build")
	attachCmd.Flags().StringP("session", "s", "", "Open this session")
}
