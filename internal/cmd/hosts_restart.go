package cmd

import (
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/spf13/cobra"
)

var hostsRestartCmd = &cobra.Command{
	Use:   "restart <key|dir>",
	Short: "Restart a running Anvil host onto its installed binary",
	Long: `Restart the host with this key, or the plain host for this directory, as
/reload-instance does: it checks the installed binary first, lets turns
finish their step, kills its shell jobs, which it lists first, and resumes
its stopped turns and queued prompts in the new binary.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runHostsRestartWith(cmd, args, func(socket string) hostCaller {
			return apiclient.New(socket, apiclient.NewID("hosts"))
		})
	},
}

func runHostsRestartWith(cmd *cobra.Command, args []string, dial func(socket string) hostCaller) error {
	return runHostAction(cmd, args, dial, hostAction{
		doing: "Restarting", question: "Restart it? [y/N] ", method: "instance.reload", verb: "restart", done: "is restarting",
	})
}

func init() {
	hostsRestartCmd.Flags().BoolP("yes", "y", false, "Restart without asking")
	hostsCmd.AddCommand(hostsRestartCmd)
}
