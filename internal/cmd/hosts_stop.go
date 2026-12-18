package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

var hostsStopCmd = &cobra.Command{
	Use:   "stop <key|dir>",
	Short: "Stop a running Anvil host",
	Long: `Stop the host with this key, or the plain host for this directory, as an
idle host stops: it lets turns finish their step, keeps queued prompts and
stopped turns for the next host of its directory, and kills its shell
jobs, which it lists first.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runHostsStopWith(cmd, args, func(socket string) hostCaller {
			return apiclient.New(socket, apiclient.NewID("hosts"))
		})
	},
}

// hostCaller calls a host's methods: the host is another process.
type hostCaller interface {
	Call(ctx context.Context, method string, params, result any) (string, error)
}

func runHostsStopWith(cmd *cobra.Command, args []string, dial func(socket string) hostCaller) error {
	return runHostAction(cmd, args, dial, hostAction{
		doing: "Stopping", question: "Stop it? [y/N] ", method: "instance.stop", verb: "stop", done: "is stopping", parks: true,
	})
}

// hostAction is something anvil hosts does to a host that kills its shell
// jobs, so it lists them and asks first.
type hostAction struct {
	// doing and question introduce the jobs and ask to go ahead.
	doing, question string
	// method is called with confirmed: true once the person agrees.
	method string
	// verb names the action in an error, and done says it worked.
	verb, done string
	// parks marks a stop, whose stopped turns and queued prompts wait for
	// the next host rather than resuming at once.
	parks bool
}

func runHostAction(cmd *cobra.Command, args []string, dial func(socket string) hostCaller, action hostAction) error {
	ep, err := findHost(args[0])
	if err != nil {
		return err
	}
	c := dial(ep.Socket)
	var preview api.ReloadPreview
	if _, err := c.Call(cmd.Context(), "instance.reload_preview", nil, &preview); err != nil {
		return fmt.Errorf("ask the host for %s which jobs it runs: %w", ep.WorkingDir, err)
	}
	out := cmd.OutOrStdout()
	if len(preview.JobsToKill) == 0 {
		fmt.Fprintf(out, "The host for %s runs no shell jobs.\n", ep.WorkingDir)
	} else {
		fmt.Fprintf(out, "%s the host for %s kills these shell jobs:\n", action.doing, ep.WorkingDir)
		for _, job := range preview.JobsToKill {
			fmt.Fprintf(out, "  %s  %s\n", job.ID, job.Command)
		}
	}
	if action.parks {
		describeParked(out, ep.WorkingDir, preview)
	}
	if yes, _ := cmd.Flags().GetBool("yes"); !yes && !confirm(cmd.InOrStdin(), out, action.question) {
		_, err := fmt.Fprintln(out, "Left the host running.")
		return err
	}
	if _, err := c.Call(cmd.Context(), action.method, map[string]bool{"confirmed": true}, nil); err != nil {
		var wire *api.Error
		if errors.As(err, &wire) && wire.Reason == api.ReasonPreflightFailed {
			return fmt.Errorf("%s the host for %s: %s", action.verb, ep.WorkingDir, wire.Message)
		}
		return fmt.Errorf("%s the host for %s: %w", action.verb, ep.WorkingDir, err)
	}
	_, err = fmt.Fprintf(out, "The host for %s %s.\n", ep.WorkingDir, action.done)
	return err
}

func init() {
	hostsStopCmd.Flags().BoolP("yes", "y", false, "Stop without asking")
	hostsCmd.AddCommand(hostsStopCmd)
}

// describeParked says which turns and prompts a stop keeps, and that
// only a host resumes them.
func describeParked(out io.Writer, dir string, preview api.ReloadPreview) {
	var queued int
	for _, items := range preview.QueuedBySession {
		queued += len(items)
	}
	if len(preview.TurnsToStop) == 0 && queued == 0 {
		return
	}
	fmt.Fprintf(out, "%s and %s; they resume when the next host for %s starts.\n",
		plural(len(preview.TurnsToStop), "running turn stops after its step", "running turns stop after their step"),
		plural(queued, "queued prompt is kept", "queued prompts are kept"), dir)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// findHost returns the running host whose key is target, or else the
// plain host for the directory target names.
func findHost(target string) (api.Endpoint, error) {
	running, err := hosts.List(apiserver.RunDir(config.GlobalDataDir()))
	if err != nil {
		return api.Endpoint{}, err
	}
	for _, ep := range running {
		if ep.Key == target {
			return ep, nil
		}
	}
	dir, err := hostDir(target)
	if err != nil {
		return api.Endpoint{}, err
	}
	for _, ep := range running {
		if ep.Key != hosts.ChiefKey && ep.WorkingDir == dir {
			return ep, nil
		}
	}
	return api.Endpoint{}, errors.New("no Anvil host runs for " + dir + "; anvil hosts lists the running ones")
}

// confirm asks question on out and reports whether the answer read from in
// is yes.
func confirm(in io.Reader, out io.Writer, question string) bool {
	fmt.Fprint(out, question)
	answer, _ := bufio.NewReader(in).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}
