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
		version.PinExecutable()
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

type attachedRun struct {
	sessionID    string
	continueLast bool
	dataDir      string
	debug        bool
	locate       func(ctx context.Context) (string, error)
}

func runAttached(cmd *cobra.Command, ep api.Endpoint, run attachedRun) error {
	debug.SetGCPercent(attachedGCPercent)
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
	if err := applyYoloFlag(cmd, ws); err != nil {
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
	win := openWindow(model, slices.Contains(ep.ChiefSessionIDs, sessionID))
	defer win.close()
	restoreStartupHandoff(sessionID, ws, model, submitParkedToHost(ctx, client, ws.ActiveSkillByName))

	notices := connectionNotices(ep, os.Environ())
	finalModel, err := win.run(ctx, model, func(program *tea.Program) {
		go func() { _ = ws.Stream(ctx, hostNotices(program.Send)) }()
		for _, notice := range notices {
			go program.Send(notice)
		}
	})
	exit := win.exit(ctx, finalModel, err)
	return finishWindow(cmd.OutOrStdout(), exit, slices.Contains(ep.ChiefSessionIDs, exit.sessionID), func(req *ui.ReloadRequest) error {
		return reloadAttached(cmd, req, win, ws.WorkingDir(), run)
	}, time.Now())
}

// connectionNotices are the notices an attached window opens with: a host
// started from another shell environment says so.
func connectionNotices(ep api.Endpoint, environ []string) []tea.Msg {
	warning := hosts.EnvWarning(ep, environ)
	if warning == "" {
		return nil
	}
	return []tea.Msg{util.InfoMsg{Type: util.InfoTypeWarn, Msg: warning, TTL: connectionNoticeTTL}}
}

func reloadAttached(cmd *cobra.Command, req *ui.ReloadRequest, win *window, workDir string, run attachedRun) error {
	return finishReload(req, reloadDeps{
		out:     cmd.OutOrStdout(),
		tracker: win.tracker,
		cleanup: win.stopReporting,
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
