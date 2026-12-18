package hosts

import (
	"context"
	"errors"
	"time"
)

const (
	IdleStop      = 15 * time.Minute
	WatchInterval = time.Minute
)

type StopReason string

const (
	StopIdle    StopReason = "idle"
	StopDirGone StopReason = "dir_gone"
	StopAsked   StopReason = "asked"
	StopSignal  StopReason = "signal"
)

type Watch struct {
	Ticks    <-chan time.Time
	Idle     func() bool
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
