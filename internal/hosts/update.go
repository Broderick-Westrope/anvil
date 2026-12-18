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

// Run watches until ctx ends.
func (w UpdateWatch) Run(ctx context.Context) {
	var last string
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.Polls:
			hash, err := w.Hash()
			if err != nil {
				slog.Warn("Failed to read the executable's build ID for updates", "error", err)
				last = ""
				continue
			}
			if hash == last && hash != w.Running {
				_ = w.Restart(ctx)
			}
			last = hash
		case <-w.Checks:
		}
	}
}
