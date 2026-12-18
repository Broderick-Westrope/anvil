package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

// clientHost is the host an attached client reaches at startup with
// first, and again with again once its stream ends while key's host lock
// is free.
type clientHost struct {
	key          string
	first, again func(context.Context) (api.Endpoint, error)
}

// chooseClientHost picks the host a bare anvil in base.dir attaches to:
// the running host that holds sessionID, and otherwise the plain host for
// base.dir. It tells out when that isn't base.dir's host.
func chooseClientHost(ctx context.Context, out io.Writer, base hostSpawn, sessionID string) (clientHost, error) {
	runDir := apiserver.RunDir(config.GlobalDataDir())
	plain := clientHost{
		key:   hosts.Key(base.executable, base.dataDir, base.dir),
		first: func(ctx context.Context) (api.Endpoint, error) { return ensureHost(ctx, base) },
	}
	plain.again = plain.first
	if sessionID == "" {
		return plain, nil
	}
	holder, ok := hostHoldingSession(runDir, sessionID)
	if !ok || holder.Key == plain.key {
		return plain, nil
	}
	_, _ = fmt.Fprintf(out, "Session %s runs in the host for %s; attaching there.\n", sessionID, holder.WorkingDir)
	fallback := base
	fallback.dir = holder.WorkingDir
	again := func(ctx context.Context) (api.Endpoint, error) { return ensureHost(ctx, fallback) }
	return clientHost{
		key: holder.Key,
		first: func(ctx context.Context) (api.Endpoint, error) {
			ep, err := hosts.Ensure(ctx, hosts.EnsureOptions{RunDir: runDir, Key: holder.Key, Timeout: hostStartTimeout})
			if errors.Is(err, hosts.ErrNoHost) {
				return again(ctx)
			}
			return ep, err
		},
		again: again,
	}, nil
}
