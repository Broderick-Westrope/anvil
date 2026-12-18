package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

// startListening serves ws over the contract and returns a func that stops.
func startListening(ctx context.Context, ws workspace.Workspace) (func(), error) {
	appWs, ok := ws.(*workspace.AppWorkspace)
	if !ok {
		return nil, errors.New("--listen needs an in-process workspace")
	}
	srv := apiserver.New(ctx, appWs, version.BuildID())
	l, err := srv.Listen(config.GlobalDataDir())
	if err != nil {
		return nil, err
	}
	slog.Info("Serving the anvil api", "socket", l.Endpoint.Socket)
	return func() {
		if err := l.Close(); err != nil {
			slog.Warn("Failed to stop the anvil api", "error", err)
		}
	}, nil
}

var apiCmd = &cobra.Command{
	Use:   "api",
	Short: "Talk to a listening Anvil window over the anvil serve contract",
	Long: `Talk to an Anvil window started with --listen. The target is the window with
--pid, or else the listening window whose working directory most deeply
contains the current directory. Calls from processes an Anvil agent started
may only read, submit or cancel turns on sessions they created, and stream
events.`,
	Example: `anvil api info
anvil api call session.list '{}'
anvil api call turn.submit '{"session_id":"...","prompt":"hello"}'
anvil api events --scopes global,session:<id> --count 20`,
}

func init() {
	apiCmd.PersistentFlags().Int("pid", 0, "Process ID of the listening window")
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
		return nil, ep, fmt.Errorf("window %d speaks protocol %d, this binary %d", ep.PID, ep.Protocol, api.Protocol)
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
	Short: "Show the listening window's identity",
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
