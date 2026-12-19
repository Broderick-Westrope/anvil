package hosts_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

func watching(t *testing.T, w hosts.Watch, minutes ...int) hosts.StopReason {
	t.Helper()
	ticks := make(chan time.Time)
	w.Ticks = ticks
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan hosts.StopReason, 1)
	go func() { done <- w.Run(ctx) }()
	start := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	for _, m := range minutes {
		select {
		case ticks <- start.Add(time.Duration(m) * time.Minute):
		case reason := <-done:
			return reason
		}
	}
	cancel()
	return <-done
}

func idle() bool { return true }

func dirThere() error { return nil }

func TestAHostIdleForTheWholeWindowStops(t *testing.T) {
	t.Parallel()
	w := hosts.Watch{Idle: idle, CheckDir: dirThere}

	require.Equal(t, hosts.StopIdle, watching(t, w, 0, 1, 14, 15, 16))
}

func TestAHostIdleForLessThanTheWindowStays(t *testing.T) {
	t.Parallel()
	w := hosts.Watch{Idle: idle, CheckDir: dirThere}

	require.Empty(t, watching(t, w, 0, 1, 14))
}

func TestWorkRestartsTheIdleWindow(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	w := hosts.Watch{CheckDir: dirThere, Idle: func() bool { return calls.Add(1) != 2 }}

	require.Empty(t, watching(t, w, 0, 10, 20), "busy at minute 10, so idle only since minute 20")
}

func TestAHostWhoseDirectoryWentStopsAtOnce(t *testing.T) {
	t.Parallel()
	w := hosts.Watch{Idle: func() bool { return false }, CheckDir: func() error { return fmt.Errorf("/wt: %w", hosts.ErrDirGone) }}

	require.Equal(t, hosts.StopDirGone, watching(t, w, 0, 1))
}

func TestTheIdleWindowIsFifteenMinutes(t *testing.T) {
	t.Parallel()
	require.Equal(t, 15*time.Minute, hosts.IdleStop)
	require.Equal(t, time.Minute, hosts.WatchInterval)
}

func TestAHostKeepsWatchingWhenItCannotTellWhetherItsDirectoryWent(t *testing.T) {
	t.Parallel()
	w := hosts.Watch{Idle: func() bool { return false }, CheckDir: func() error { return errors.New("stat /wt: input/output error") }}

	require.Empty(t, watching(t, w, 0, 1, 2))
}
