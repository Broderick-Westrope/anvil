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

type window struct {
	herdr       *herdr.Reporter
	termination *terminationWatch
	tracker     recoveryCloser
	clean       bool
}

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
