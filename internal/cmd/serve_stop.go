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

const signalDrain = 10 * time.Second

type hostDrain struct {
	deadline time.Duration
	opts     agent.DrainOptions
}

func drainFor(reason hosts.StopReason) hostDrain {
	if reason == hosts.StopSignal {
		return hostDrain{deadline: signalDrain, opts: agent.DrainOptions{NoCompactionExtension: true, GrantsFirst: true}}
	}
	return hostDrain{deadline: agent.DefaultDrainDeadline}
}

func stopHost(ctx context.Context, l *apiserver.Listening, a *app.App, drain hostDrain) error {
	l.SetState(api.HostStopping)
	return errors.Join(l.StopServing(), a.Drain(ctx, drain.deadline, drain.opts))
}

func abandonHost(ctx context.Context, l *apiserver.Listening, a *app.App, why string) error {
	l.SetState(api.HostStopping)
	return errors.Join(l.StopServing(), a.Drain(ctx, 0, agent.DrainOptions{NoCompactionExtension: true}), a.AbandonRestart(ctx, why))
}
