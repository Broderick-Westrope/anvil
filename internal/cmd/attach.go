package cmd

import (
	"fmt"
	"path/filepath"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	anvillog "github.com/Broderick-Westrope/anvil/internal/log"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/spf13/cobra"
)

var attachCmd = &cobra.Command{
	Use:   "attach",
	Short: "Run the TUI attached to a window started with --listen",
	Long: `Run the TUI against another Anvil window over the anvil serve contract
instead of in this process. The window does the work; this TUI shows it and
sends what you type, and several attached TUIs can share one window.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		pid, _ := cmd.Flags().GetInt("pid")
		attachAny, _ := cmd.Flags().GetBool("attach-any")
		sessionID, _ := cmd.Flags().GetString("session")
		debug, _ := cmd.Flags().GetBool("debug")
		dataDir, _ := cmd.Flags().GetString("data-dir")

		cwd, err := ResolveCwd(cmd)
		if err != nil {
			return err
		}
		ep, err := apiclient.Discover(config.GlobalDataDir(), pid, cwd)
		if err != nil {
			return err
		}
		if ep.BuildID != version.BuildID() && !attachAny {
			return fmt.Errorf("window %d runs a different build (%s, this is %s); pass --attach-any to attach anyway", ep.PID, ep.BuildID, version.BuildID())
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
}

// runAttached runs the TUI as a client of the instance at ep.
func runAttached(cmd *cobra.Command, ep api.Endpoint, run attachedRun) error {
	store, err := config.Init(ep.WorkingDir, run.dataDir, run.debug)
	if err != nil {
		return err
	}
	anvillog.Setup(filepath.Join(store.Config().Options.ProjectDirectory, "logs", "anvil-attach.log"), run.debug)

	client := apiclient.New(ep.Socket, apiclient.NewID("tui"))
	ws, err := remote.Attach(cmd.Context(), client, store)
	if err != nil {
		return err
	}
	model := ui.New(common.DefaultCommon(ws), run.sessionID, run.continueLast)
	program := tea.NewProgram(model, tea.WithContext(cmd.Context()))
	go ws.Subscribe(program)
	finalModel, err := program.Run()
	if err != nil {
		return err
	}
	if finalUI, ok := finalModel.(*ui.UI); ok {
		printResumeHint(cmd.OutOrStdout(), finalUI.SessionID(), finalUI.SessionTitle(), false, time.Now())
	}
	return nil
}

func init() {
	attachCmd.Flags().Int("pid", 0, "Process ID of the listening window")
	attachCmd.Flags().Bool("attach-any", false, "Attach even when the window runs a different build")
	attachCmd.Flags().StringP("session", "s", "", "Open this session")
}
