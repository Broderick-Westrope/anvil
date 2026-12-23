package cmd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/herdr"
	"github.com/Broderick-Westrope/anvil/internal/recovery"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/termstatus"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	uv "github.com/charmbracelet/ultraviolet"
)

type window struct {
	herdr *herdr.Reporter
	// statusConfig is set when the window reports to its terminal itself
	// (termstatus), and status once its program exists.
	statusConfig *termstatus.Config
	status       *termstatus.Reporter
	termination  *terminationWatch
	tracker      recoveryCloser
	clean        bool
}

func openWindow(model *ui.UI, chief bool) *window {
	w := &window{herdr: startHerdrReporter(chief), termination: watchTermination()}
	if w.herdr != nil {
		model.SetHerdrHandler(w.herdr.Update)
	} else if termstatus.Enabled(reload.StartupEnv()) {
		w.statusConfig = &termstatus.Config{Chief: chief, Token: reload.StartupResumeToken()}
		model.SetHerdrHandler(w.reportStatus)
	}
	tracker, err := recovery.NewTracker(filepath.Join(config.GlobalDataDir(), "recovery"))
	if err != nil {
		slog.Error("Failed to enable session recovery", "error", err)
	} else {
		w.tracker = tracker
		model.SetRecoveryHandler(tracker.Track)
	}
	return w
}

func (w *window) run(ctx context.Context, model *ui.UI, start func(*tea.Program)) (tea.Model, error) {
	inputFilter := ui.NewFilter()
	var env uv.Environ = os.Environ()
	program := tea.NewProgram(
		model,
		tea.WithEnvironment(env),
		tea.WithContext(ctx),
		tea.WithFilter(inputFilter.Filter),
	)
	if w.statusConfig != nil {
		w.status = termstatus.Start(*w.statusConfig, func(report string) {
			program.Send(tea.RawMsg{Msg: report})
		})
	}
	start(program)
	releaseIdleMemory(ctx)
	return program.Run()
}

// windowExit is how a window's TUI ended.
type windowExit struct {
	err          error
	clean        bool
	reload       *ui.ReloadRequest
	sessionID    string
	sessionTitle string
}

// exit gathers how the TUI ended from what its program returned. A crash is
// never a clean exit, so it leaves the recovery record behind.
func (w *window) exit(ctx context.Context, final tea.Model, err error) windowExit {
	if err != nil {
		return windowExit{err: err}
	}
	exit := windowExit{clean: w.exitedCleanly(ctx)}
	if finalUI, ok := final.(*ui.UI); ok {
		exit.reload = finalUI.ReloadRequest()
		exit.sessionID = finalUI.SessionID()
		exit.sessionTitle = finalUI.SessionTitle()
	}
	return exit
}

// finishWindow ends a window once its TUI has: a crash is an error, a reload
// asked for runs only after a clean exit, and otherwise it prints how to
// resume the session that was open.
func finishWindow(out io.Writer, exit windowExit, chief bool, reload func(*ui.ReloadRequest) error, now time.Time) error {
	if exit.err != nil {
		slog.Error("TUI run error", "error", exit.err)
		return errors.New("Anvil crashed. Please copy the stacktrace above and open an issue at https://github.com/Broderick-Westrope/anvil/issues/new?template=bug.yml") //nolint:staticcheck
	}
	if exit.reload != nil && exit.clean {
		return reload(exit.reload)
	}
	printResumeHint(out, exit.sessionID, exit.sessionTitle, chief, now)
	return nil
}

func (w *window) exitedCleanly(ctx context.Context) bool {
	w.clean = ctx.Err() == nil && !w.termination.Received()
	return w.clean
}

// reportStatus passes the model's snapshot to the terminal. It runs on the
// UI goroutine, which starts only after run sets w.status.
func (w *window) reportStatus(s herdr.State) {
	w.status.Update(termstatus.State{
		Status:       termstatus.Status(s.Status),
		Message:      s.Message,
		SessionID:    s.SessionID,
		SessionTitle: s.SessionTitle,
	})
}

// stopReporting stops status reports before a reload replaces the window,
// leaving what the terminal holds for the replacement to update.
func (w *window) stopReporting() {
	w.herdr.Close()
	w.status.Close(io.Discard, false)
}

func (w *window) close() {
	if w.tracker != nil {
		if err := w.tracker.Close(w.clean); err != nil {
			slog.Error("Failed to close session recovery record", "error", err)
		}
	}
	w.termination.Stop()
	w.herdr.Close()
	w.status.Close(os.Stdout, w.clean)
}
