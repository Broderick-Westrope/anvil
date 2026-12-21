package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/home"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/google/uuid"
)

// chiefWatchTimeout bounds one run of a watch's command.
const chiefWatchTimeout = 2 * time.Minute

// maxChiefWatchOutput bounds, in bytes, how much of a run's output reaches
// the chief.
const maxChiefWatchOutput = 8000

// WatchForChief runs each options.chief.watches command now and then
// every interval until ctx ends, in the chief's process only. Whatever a
// run prints reaches the chief as an update that wakes it.
func (app *App) WatchForChief(ctx context.Context) {
	for _, watch := range app.chiefWatches() {
		ticker := time.NewTicker(watch.watch.Interval())
		go func() {
			defer ticker.Stop()
			watch.loop(ctx, ticker.C)
		}()
	}
}

// chiefWatches returns the configured watches, or none outside the
// chief's process.
func (app *App) chiefWatches() []chiefWatch {
	if app.config.Overrides().ChiefSessionID == "" {
		return nil
	}
	var watches []chiefWatch
	for _, w := range app.config.Config().Options.ChiefWatches() {
		watches = append(watches, chiefWatch{watch: w, run: runWatchCommand, notify: app.notifyChief})
	}
	return watches
}

type chiefWatch struct {
	watch  config.ChiefWatch
	run    func(ctx context.Context, command string) (string, error)
	notify func(source, text string)
}

func (c chiefWatch) loop(ctx context.Context, ticks <-chan time.Time) {
	for {
		c.once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

func (c chiefWatch) once(ctx context.Context) {
	runCtx, cancel := context.WithTimeout(ctx, chiefWatchTimeout)
	defer cancel()
	out, err := c.run(runCtx, c.watch.Command)
	if err != nil {
		slog.Warn("A chief watch failed", "watch", c.watch.Name, "error", err)
		return
	}
	out = strings.TrimSpace(out)
	if out == "" {
		return
	}
	slog.Info("A chief watch found something", "watch", c.watch.Name, "lines", strings.Count(out, "\n")+1)
	c.notify("watch:"+c.watch.Name, chiefWatchNotice(c.watch.Name, out))
}

// chiefWatchNotice is the update the chief reads for a run's output.
func chiefWatchNotice(name, out string) string {
	if len(out) > maxChiefWatchOutput {
		out = strings.ToValidUTF8(out[:maxChiefWatchOutput], "") + "\n[output cut]"
	}
	return fmt.Sprintf("- Watch %q found these, new since its last run:\n%s", name, out)
}

func runWatchCommand(ctx context.Context, command string) (string, error) {
	dir := home.Dir()
	if dir == "" {
		return "", fmt.Errorf("no home directory to run from")
	}
	var stdout, stderr bytes.Buffer
	err := shell.Run(ctx, shell.RunOptions{Command: command, Cwd: dir, Env: os.Environ(), Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// notifyChief queues text as an update for the chief that wakes it.
func (app *App) notifyChief(source, text string) {
	chief := app.config.Overrides().ChiefSessionID
	if chief == "" {
		slog.Warn("A chief watch found something, but there is no chief to tell", "source", source)
		return
	}
	app.waker().store.AddChildResult(jobevents.ChildResult{
		CallID: "watch-" + uuid.NewString(), Kind: jobevents.ResultUpdate, SessionID: chief, Source: source,
		Text: text, Wake: jobevents.WakeFree,
	})
}
