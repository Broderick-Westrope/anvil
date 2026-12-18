package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/spf13/cobra"
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Run the headless host for a working directory",
	Long: `Run every session of one working directory in this process, with no TUI,
serving them over the anvil serve contract. A bare anvil starts one when
ANVIL_HOSTS=1 and attaches to it; there is rarely a reason to run it by hand.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		cwd, err := ResolveCwd(cmd)
		if err != nil {
			return err
		}
		dir, err := hostDir(cwd)
		if err != nil {
			return err
		}
		exe, err := hostExecutable()
		if err != nil {
			return err
		}
		if strings.Contains(exe, string(filepath.Separator)+"go-build") {
			return errors.New("a host can't run from a go run build; run standalone instead")
		}
		dataDir := absDataDir(cmd)
		runDir := apiserver.RunDir(config.GlobalDataDir())
		key := hosts.Key(exe, dataDir, dir)
		release, err := hosts.Claim(runDir, key)
		if err != nil {
			return fmt.Errorf("claim host %s for %s: %w", key, dir, err)
		}
		defer release()
		token, _ := jobstore.StartToken(os.Getpid())
		if err := hosts.WriteEndpoint(runDir, api.Endpoint{
			PID: os.Getpid(), Key: key, Executable: exe, StartToken: token,
			WorkingDir: dir, State: api.HostStarting, BuildID: version.BuildID(), Protocol: api.Protocol,
		}); err != nil {
			return err
		}
		defer hosts.RemoveEndpoint(runDir, key)

		ws, cleanup, err := setupLocalWorkspace(cmd, false, "")
		if err != nil {
			return err
		}
		defer cleanup()
		appWs, ok := ws.(*workspace.AppWorkspace)
		if !ok {
			return errors.New("anvil serve needs an in-process workspace")
		}
		appWs.App().EnableJobWake()

		ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		signal.Ignore(syscall.SIGHUP)
		srv := apiserver.New(ctx, appWs, version.BuildID())
		l, err := srv.ListenHost(config.GlobalDataDir(), apiserver.HostOptions{Key: key, Executable: exe, StartToken: token})
		if err != nil {
			return err
		}
		slog.Info("Serving as the host", "dir", dir, "key", key, "socket", l.Endpoint.Socket)
		<-ctx.Done()
		slog.Info("Stopping the host", "dir", dir)
		return l.Close()
	},
}
