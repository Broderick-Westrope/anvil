package cmd

import (
	"context"
	"errors"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

// signalDrain is how long a host stopped by SIGTERM lets turns finish
// their step: launchd and systemd kill what's left after seconds.
const signalDrain = 10 * time.Second

// hostDrain is how a stopping host drains.
type hostDrain struct {
	deadline time.Duration
	opts     agent.DrainOptions
}

// drainFor returns how a host stopping for reason drains. One stopped by
// a signal may be killed before it ends, so it writes grants first and
// gives a compaction no longer than a turn.
func drainFor(reason hosts.StopReason) hostDrain {
	if reason == hosts.StopSignal {
		return hostDrain{deadline: signalDrain, opts: agent.DrainOptions{NoCompactionExtension: true, GrantsFirst: true}}
	}
	return hostDrain{deadline: agent.DefaultDrainDeadline}
}

// stopHost says the host is stopping, stops serving and drains, which
// kills its shell jobs and leaves resume markers and carried prompts for
// the next host of its directory.
func stopHost(ctx context.Context, l *apiserver.Listening, a *app.App, drain hostDrain) error {
	l.SetState(api.HostStopping)
	return errors.Join(l.StopServing(), a.Drain(ctx, drain.deadline, drain.opts))
}

// abandonHost stops a host whose directory is gone: no host will run
// there again, so it cancels its turns at once, kills its shell jobs and
// drops what the drain would leave to resume, telling each session why.
func abandonHost(ctx context.Context, l *apiserver.Listening, a *app.App, why string) error {
	l.SetState(api.HostStopping)
	return errors.Join(l.StopServing(), a.Drain(ctx, 0, agent.DrainOptions{NoCompactionExtension: true}), a.AbandonRestart(ctx, why))
}
