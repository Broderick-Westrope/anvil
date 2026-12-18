package hosts

import (
	"context"
	"log/slog"
	"time"
)

// UpdateWatch restarts a host by itself for a new binary installed over
// its executable.
type UpdateWatch struct {
	// Polls drives each hash of the executable.
	Polls <-chan time.Time
	// Checks drives each check of whether a host with an update waiting
	// has gone quiet.
	Checks <-chan time.Time
	// Running is the build ID of this process's binary.
	Running string
	// Hash reads the build ID of the executable on disk now.
	Hash func() (string, error)
	// Busy reports whether the host has work a restart would interrupt.
	Busy func() bool
	// LastInput is when a client last did anything.
	LastInput func() time.Time
	// Restart starts the restart, failing when the new binary fails its
	// preflight.
	Restart func(ctx context.Context) error
	// Ready publishes the build waiting for a restart, or "" for none.
	Ready func(buildID string)
}

// InputQuiet is how long a host waits after a client's last input before
// restarting by itself, so a restart doesn't land while someone reads.
const InputQuiet = 30 * time.Second

// Run watches until ctx ends.
func (w UpdateWatch) Run(ctx context.Context) {
	var last, pending string
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-w.Polls:
			hash, err := w.Hash()
			if err != nil {
				slog.Warn("Failed to read the executable's build ID for updates", "error", err)
				last = ""
				continue
			}
			switch {
			case hash == last && hash != w.Running:
				pending = w.try(ctx, now, hash)
			case pending != "":
				pending = ""
				w.Ready("")
			}
			last = hash
		case now := <-w.Checks:
			if pending != "" {
				pending = w.try(ctx, now, pending)
			}
		}
	}
}

// try restarts the host onto build when it is quiet, and otherwise says
// the update is ready. It returns the build still waiting, "" once the
// restart has started.
func (w UpdateWatch) try(ctx context.Context, now time.Time, build string) string {
	if w.Busy() || now.Sub(w.LastInput()) < InputQuiet {
		w.Ready(build)
		return build
	}
	_ = w.Restart(ctx)
	return ""
}
