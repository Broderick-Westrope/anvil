package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/spf13/cobra"
)

var apiCmd = &cobra.Command{
	Use:   "api",
	Short: "Talk to a running Anvil host over the anvil serve contract",
	Long: `Talk to a running Anvil host; this never starts one. The target is the
host with --pid, or else the first that matches of: the host this command
runs under (an agent's shell), the host of this executable whose working
directory most deeply contains the current directory, and the chief host.
Calls from processes an Anvil agent started may only read, submit or cancel
turns on sessions they created, and stream events.`,
	Example: `anvil api info
anvil api call session.list '{}'
anvil api call turn.submit '{"session_id":"...","prompt":"hello"}'
anvil api events --scopes global,session:<id> --count 20`,
}

func init() {
	apiCmd.PersistentFlags().Int("pid", 0, "Process ID of the host")
	apiCmd.PersistentFlags().String("client", "", "Client ID to send (default: a fresh one per invocation)")
	apiEventsCmd.Flags().String("scopes", api.ScopeGlobal, "Comma-separated scopes: global, project, session:<id>, session:*")
	apiEventsCmd.Flags().String("since", "", "Resume after this cursor")
	apiEventsCmd.Flags().Int("count", 0, "Stop after this many events (0: no limit)")
	apiEventsCmd.Flags().String("until-type", "", "Stop after the first event of this type")
	apiEventsCmd.Flags().Duration("timeout", 0, "Stop after this long (0: no limit)")
	apiCmd.AddCommand(apiInfoCmd, apiCallCmd, apiEventsCmd)
}

// apiClient finds the target window and returns a client for it.
func apiClient(cmd *cobra.Command) (*apiclient.Client, api.Endpoint, error) {
	pid, _ := cmd.Flags().GetInt("pid")
	id, _ := cmd.Flags().GetString("client")
	if id == "" {
		id = apiclient.NewID("cli")
	}
	cwd, err := ResolveCwd(cmd)
	if err != nil {
		return nil, api.Endpoint{}, err
	}
	dataDir, _ := cmd.Flags().GetString("data-dir")
	if dataDir == "" {
		dataDir = config.GlobalDataDir()
	}
	ep, err := apiclient.Discover(dataDir, pid, cwd)
	if err != nil {
		return nil, api.Endpoint{}, err
	}
	if ep.Protocol != api.Protocol {
		return nil, ep, fmt.Errorf("host %d speaks protocol %d, this binary %d", ep.PID, ep.Protocol, api.Protocol)
	}
	return apiclient.New(ep.Socket, id), ep, nil
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

var apiInfoCmd = &cobra.Command{
	Use:   "info",
	Short: "Show the host's identity",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		c, _, err := apiClient(cmd)
		if err != nil {
			return err
		}
		info, err := c.Info(cmd.Context())
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), info)
	},
}

var apiCallCmd = &cobra.Command{
	Use:   "call <method> [params-json]",
	Short: "Call a method; prints the result, or the error and exits non-zero",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, _, err := apiClient(cmd)
		if err != nil {
			return err
		}
		var params json.RawMessage = []byte("{}")
		if len(args) == 2 {
			params = json.RawMessage(args[1])
			if !json.Valid(params) {
				return errors.New("params must be valid JSON")
			}
		}
		var result json.RawMessage
		seq, err := c.Call(cmd.Context(), args[0], params, &result)
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), map[string]any{"result": result, "seq": seq})
	},
}

var apiEventsCmd = &cobra.Command{
	Use:   "events",
	Short: "Print the event stream as one JSON event per line",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		c, _, err := apiClient(cmd)
		if err != nil {
			return err
		}
		scopes, _ := cmd.Flags().GetString("scopes")
		since, _ := cmd.Flags().GetString("since")
		count, _ := cmd.Flags().GetInt("count")
		untilType, _ := cmd.Flags().GetString("until-type")
		timeout, _ := cmd.Flags().GetDuration("timeout")
		ctx := cmd.Context()
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		errDone := errors.New("done")
		seen := 0
		enc := json.NewEncoder(cmd.OutOrStdout())
		err = c.Events(ctx, strings.Split(scopes, ","), since, func(ev api.Event) error {
			if err := enc.Encode(ev); err != nil {
				return err
			}
			seen++
			if (count > 0 && seen >= count) || (untilType != "" && ev.Type == untilType) {
				return errDone
			}
			return nil
		})
		if errors.Is(err, errDone) || errors.Is(err, context.DeadlineExceeded) {
			return nil
		}
		return err
	},
}
