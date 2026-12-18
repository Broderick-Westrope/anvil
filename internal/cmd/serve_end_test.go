package cmd

import (
	"context"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
)

// pendingEvents is a host's event channels, each with room for one.
type pendingEvents struct {
	signals chan os.Signal
	asked   chan struct{}
	watched chan hosts.StopReason
	dirGone chan struct{}
	ready   chan restartTarget
}

func newPendingEvents() *pendingEvents {
	return &pendingEvents{
		signals: make(chan os.Signal, 1), asked: make(chan struct{}, 1), watched: make(chan hosts.StopReason, 1),
		dirGone: make(chan struct{}, 1), ready: make(chan restartTarget, 1),
	}
}

func (p *pendingEvents) events(ctx context.Context) hostEvents {
	return hostEvents{signals: p.signals, asked: p.asked, watched: p.watched, dirGone: p.dirGone, ready: p.ready, done: ctx.Done()}
}

func TestAHostEndsWithTheRestartWhenNothingElseHappened(t *testing.T) {
	t.Parallel()
	p := newPendingEvents()
	p.ready <- restartTarget{exe: "/bin/anvil", buildID: "b2"}

	end := p.events(t.Context()).await()

	require.Equal(t, hostEnd{restart: &restartTarget{exe: "/bin/anvil", buildID: "b2"}}, end)
}

func TestAStopThatRacesAFinishedRestartWins(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		fire func(p *pendingEvents)
		want hosts.StopReason
	}{
		"SIGTERM":       {fire: func(p *pendingEvents) { p.signals <- syscall.SIGTERM }, want: hosts.StopSignal},
		"instance.stop": {fire: func(p *pendingEvents) { p.asked <- struct{}{} }, want: hosts.StopAsked},
		"idle":          {fire: func(p *pendingEvents) { p.watched <- hosts.StopIdle }, want: hosts.StopIdle},
		"dir gone":      {fire: func(p *pendingEvents) { p.dirGone <- struct{}{} }, want: hosts.StopDirGone},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for range 50 {
				p := newPendingEvents()
				p.ready <- restartTarget{exe: "/bin/anvil"}
				tc.fire(p)

				end := p.events(t.Context()).await()

				require.Nil(t, end.restart, "a stop never execs")
				require.Equal(t, tc.want, end.reason)
			}
		})
	}
}

func TestAHostWhoseCommandEndsStopsInsteadOfRestarting(t *testing.T) {
	t.Parallel()
	p := newPendingEvents()
	p.ready <- restartTarget{exe: "/bin/anvil"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	end := p.events(ctx).await()

	require.Nil(t, end.restart)
	require.Equal(t, hosts.StopSignal, end.reason)
}
