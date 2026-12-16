package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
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
	Short: "Run the TUI attached to a window started with --listen (spike)",
	Long: `Run the TUI against another Anvil window over the anvil serve contract
instead of in this process. A spike: methods the contract doesn't carry yet
do nothing, and are listed when the TUI exits.`,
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
		store, err := config.Init(ep.WorkingDir, dataDir, debug)
		if err != nil {
			return err
		}
		anvillog.Setup(filepath.Join(store.Config().Options.ProjectDirectory, "logs", "anvil-attach.log"), debug)

		client := apiclient.New(ep.Socket, apiclient.NewID("tui"))
		ws, err := remote.Attach(cmd.Context(), client, store)
		if err != nil {
			return err
		}
		model := ui.New(common.DefaultCommon(ws), sessionID, false)
		program := tea.NewProgram(model, tea.WithContext(cmd.Context()))
		go ws.Subscribe(program)
		_, runErr := program.Run()
		if missing := ws.NotCarried(); len(missing) > 0 {
			_, _ = fmt.Fprintf(os.Stderr, "Methods the TUI called that the contract doesn't carry yet (%d):\n", len(missing))
			for _, m := range missing {
				_, _ = fmt.Fprintf(os.Stderr, "  %s\n", m)
			}
		}
		return runErr
	},
}

func init() {
	attachCmd.Flags().Int("pid", 0, "Process ID of the listening window")
	attachCmd.Flags().Bool("attach-any", false, "Attach even when the window runs a different build")
	attachCmd.Flags().StringP("session", "s", "", "Open this session")
}
