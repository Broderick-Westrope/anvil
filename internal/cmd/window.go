package cmd

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/herdr"
	"github.com/Broderick-Westrope/anvil/internal/recovery"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	uv "github.com/charmbracelet/ultraviolet"
)

// window is what an interactive TUI runs beside the model, whether it runs
// the agent itself or is attached to a host: Herdr status, session
// recovery, the input filter and the termination watch.
type window struct {
	herdr       *herdr.Reporter
	termination *terminationWatch
	tracker     recoveryCloser // Nil when session recovery is disabled.
	clean       bool
}

// openWindow starts the window and wires it into model. chief makes the
// Herdr pane's resume command reopen the chief. Close it with close.
func openWindow(model *ui.UI, chief bool) *window {
	w := &window{herdr: startHerdrReporter(chief), termination: watchTermination()}
	if w.herdr != nil {
		model.SetHerdrHandler(w.herdr.Update)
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

// run runs model until it quits, calling start with the program first so
// the caller can stream events into it.
func (w *window) run(ctx context.Context, model *ui.UI, start func(*tea.Program)) (tea.Model, error) {
	inputFilter := ui.NewFilter()
	var env uv.Environ = os.Environ()
	program := tea.NewProgram(
		model,
		tea.WithEnvironment(env),
		tea.WithContext(ctx),
		tea.WithFilter(inputFilter.Filter),
	)
	start(program)
	releaseIdleMemory(ctx)
	finalModel, err := program.Run()
	if err != nil {
		slog.Error("TUI run error", "error", err)
		return finalModel, errors.New("Anvil crashed. Please copy the stacktrace above and open an issue at https://github.com/Broderick-Westrope/anvil/issues/new?template=bug.yml") //nolint:staticcheck
	}
	return finalModel, nil
}

// exitedCleanly reports whether the TUI quit because the user quit it,
// rather than for a cancelled context or a termination signal, and keeps
// the answer for close: only a clean exit discards the recovery record.
func (w *window) exitedCleanly(ctx context.Context) bool {
	w.clean = ctx.Err() == nil && !w.termination.Received()
	return w.clean
}

func (w *window) close() {
	if w.tracker != nil {
		if err := w.tracker.Close(w.clean); err != nil {
			slog.Error("Failed to close session recovery record", "error", err)
		}
	}
	w.termination.Stop()
	w.herdr.Close()
}
