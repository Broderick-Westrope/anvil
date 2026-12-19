package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/lineage"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

var hostsCmd = &cobra.Command{
	Use:   "hosts",
	Short: "List the running Anvil hosts",
	Long: `List the headless hosts that run each directory's sessions: one per
directory per executable, started by a bare anvil unless --standalone.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		running, err := hosts.List(apiserver.RunDir(config.GlobalDataDir()))
		if err != nil {
			return err
		}
		if len(running) == 0 {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "No Anvil hosts are running.")
			return err
		}
		activity := make([][3]string, len(running))
		var wg sync.WaitGroup
		for i, ep := range running {
			wg.Go(func() {
				busy, queued, jobs := hostActivity(cmd.Context(), ep)
				activity[i] = [3]string{busy, queued, jobs}
			})
		}
		wg.Wait()
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "KEY\tPID\tSTATE\tBUILD\tBUSY\tQUEUED\tJOBS\tDIRECTORY")
		for i, ep := range running {
			a := activity[i]
			fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n", ep.Key, ep.PID, ep.State, ep.BuildID, a[0], a[1], a[2], ep.WorkingDir)
		}
		return w.Flush()
	},
}

const hostActivityTimeout = 2 * time.Second

func hostActivity(ctx context.Context, ep api.Endpoint) (busy, queued, jobs string) {
	busy, queued, jobs = "?", "?", "?"
	ctx, cancel := context.WithTimeout(ctx, hostActivityTimeout)
	defer cancel()
	c := apiclient.New(ep.Socket, apiclient.NewID("hosts"))
	var state api.InstanceState
	if _, err := c.Call(ctx, "instance.get", nil, &state); err == nil {
		busy = "no"
		if state.Busy {
			busy = "yes"
		}
		queued = strconv.Itoa(state.QueuedTotal)
	}
	errSnapshot := errors.New("snapshot read")
	_ = c.Events(ctx, []string{api.ScopeProject}, "", func(ev api.Event) error {
		var snap api.Snapshot
		if ev.Type != api.EventSnapshot || json.Unmarshal(ev.Data, &snap) != nil {
			return errSnapshot
		}
		running := 0
		for _, job := range snap.Scopes[api.ScopeProject].Jobs {
			if !job.Done && !job.Removed {
				running++
			}
		}
		jobs = strconv.Itoa(running)
		return errSnapshot
	})
	return busy, queued, jobs
}

var hostsEnsureCmd = &cobra.Command{
	Use:   "ensure",
	Short: "Print the endpoint of the host for a directory or session, starting it when needed",
	Long: `Print the endpoint JSON of the host for the current directory (or --cwd), of
the host running --session, or of the chief host (--chief), which also runs
the chief's and its leads' sessions. Only a caller with a terminal, and not
running under an Anvil instance, starts a host, so a host never inherits an
editor's or an agent's environment; any other caller gets a running host or
an error.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		runDir := apiserver.RunDir(config.GlobalDataDir())
		dir, _ := cmd.Flags().GetString("cwd")
		if chief, _ := cmd.Flags().GetBool("chief"); chief {
			return printChiefHost(cmd)
		}
		if sessionID, _ := cmd.Flags().GetString("session"); sessionID != "" {
			route, err := routeSession(cmd.Context(), runDir, sessionID)
			if err != nil {
				return err
			}
			if route.chief {
				return printChiefHost(cmd)
			}
			if route.held {
				return printJSON(cmd.OutOrStdout(), route.holder)
			}
			sess := route.session
			if _, err := os.Stat(sess.WorkingDir); err != nil {
				return fmt.Errorf("session %s's directory is gone: %s", sess.ID, sess.WorkingDir)
			}
			dir = sess.WorkingDir
		}
		spawn, err := plainHostSpawn(cmd, dir)
		if err != nil {
			return err
		}
		ep, err := reachHost(cmd.Context(), spawn, mayStartHost(cmd))
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), ep)
	},
}

func init() {
	hostsEnsureCmd.Flags().String("session", "", "Session ID or hash prefix whose host to print")
	hostsEnsureCmd.Flags().Bool("chief", false, "Print the chief host")
	hostsEnsureCmd.MarkFlagsMutuallyExclusive("chief", "session")
	hostsCmd.AddCommand(hostsEnsureCmd)
}

func printChiefHost(cmd *cobra.Command) error {
	spawn, err := plainHostSpawn(cmd, "")
	if err != nil {
		return err
	}
	spawn.chief = &chiefSpawn{herdrPane: os.Getenv("HERDR_PANE_ID")}
	ep, err := reachChiefHost(cmd.Context(), spawn, mayStartHost(cmd))
	if err != nil {
		return err
	}
	return printJSON(cmd.OutOrStdout(), ep)
}

func hostHoldingSession(runDir, sessionID string) (api.Endpoint, bool) {
	running, err := hosts.List(runDir)
	if err != nil {
		return api.Endpoint{}, false
	}
	for _, ep := range running {
		if slices.Contains(ep.SessionIDs, sessionID) {
			return ep, true
		}
	}
	return api.Endpoint{}, false
}

func plainHostSpawn(cmd *cobra.Command, dir string) (hostSpawn, error) {
	exe, err := hostExecutable()
	if err != nil {
		return hostSpawn{}, err
	}
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return hostSpawn{}, fmt.Errorf("find the current directory: %w", err)
		}
	}
	if dir, err = hostDir(dir); err != nil {
		return hostSpawn{}, err
	}
	debug, _ := cmd.Flags().GetBool("debug")
	return hostSpawn{executable: exe, dir: dir, dataDir: absDataDir(cmd), debug: debug, environ: os.Environ()}, nil
}

func reachHost(ctx context.Context, spawn hostSpawn, mayStart bool) (api.Endpoint, error) {
	if mayStart {
		return ensureHost(ctx, spawn)
	}
	ep, err := hosts.Ensure(ctx, spawn.ensureOptions(false))
	if errors.Is(err, hosts.ErrNoHost) {
		return api.Endpoint{}, fmt.Errorf("no Anvil host runs for %s; run anvil there from a terminal to start one", spawn.dir)
	}
	if err != nil {
		return api.Endpoint{}, fmt.Errorf("reach the Anvil host for %s: %w", spawn.dir, err)
	}
	return ep, nil
}

func mayStartHost(cmd *cobra.Command) bool {
	return callerHasTerminal(cmd) && !runsUnderAnvil(cmd.Context())
}

func callerHasTerminal(cmd *cobra.Command) bool {
	return hasTerminal([]any{cmd.InOrStdin(), cmd.OutOrStdout()}, controllingTerminal)
}

// hasTerminal reports whether a caller with these standard streams has a
// terminal: one of the streams is one, or, when either is a file, the
// process has a controlling terminal.
func hasTerminal(streams []any, controllingTerminal func() bool) bool {
	sawFile := false
	for _, s := range streams {
		f, ok := s.(*os.File)
		if !ok {
			continue
		}
		if term.IsTerminal(f.Fd()) {
			return true
		}
		sawFile = true
	}
	return sawFile && controllingTerminal()
}

func controllingTerminal() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	_ = tty.Close()
	return true
}

// runsUnderAnvil reports whether this process descends from a live Anvil
// instance, such as an agent's shell under a terminal-attached Anvil. It
// fails closed: an unreadable instance list or process tree counts as
// running under one.
func runsUnderAnvil(ctx context.Context) bool {
	_, ancestors, err := lineage.Read(os.Getpid())
	if err != nil {
		return true
	}
	conn, err := db.ConnectGlobal(ctx)
	if err != nil {
		return true
	}
	defer func() { _ = db.ReleaseGlobal() }()
	var tree []int
	for _, a := range ancestors {
		tree = append(tree, a.PID)
	}
	return jobstore.UnderLiveInstance(ctx, db.New(conn), tree)
}
