package hosts

import (
	"context"
	"errors"
	"time"
)

const (
	// IdleStop is how long a host stays up with no client and no work.
	IdleStop = 15 * time.Minute
	// WatchInterval is how often a host checks its directory and whether
	// it is idle.
	WatchInterval = time.Minute
)

// StopReason is why a host stops.
type StopReason string

const (
	// StopIdle: no client and no work for IdleStop.
	StopIdle StopReason = "idle"
	// StopDirGone: the host's directory was removed or replaced.
	StopDirGone StopReason = "dir_gone"
	// StopAsked: anvil hosts stop asked it to.
	StopAsked StopReason = "asked"
	// StopSignal: SIGTERM or SIGINT, as at logout or reboot.
	StopSignal StopReason = "signal"
)

// Watch decides when a host stops by itself.
type Watch struct {
	// Ticks drives each check, every WatchInterval in a host.
	Ticks <-chan time.Time
	// Idle reports whether the host has no client and no work.
	Idle func() bool
	// CheckDir fails with ErrDirGone once the host's directory is gone.
	CheckDir func() error
}

// Run checks at each tick until the host should stop, and returns why, or
// "" once ctx ends. Idleness is measured between ticks, so work that comes
// and goes between two ticks goes unseen.
func (w Watch) Run(ctx context.Context) StopReason {
	var idleSince time.Time
	for {
		var now time.Time
		select {
		case <-ctx.Done():
			return ""
		case now = <-w.Ticks:
		}
		if errors.Is(w.CheckDir(), ErrDirGone) {
			return StopDirGone
		}
		if !w.Idle() {
			idleSince = time.Time{}
			continue
		}
		if idleSince.IsZero() {
			idleSince = now
		}
		if now.Sub(idleSince) >= IdleStop {
			return StopIdle
		}
	}
}
