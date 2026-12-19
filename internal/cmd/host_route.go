package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

type clientHost struct {
	key          string
	first, again func(context.Context) (api.Endpoint, error)
}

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
	route, err := routeSession(ctx, runDir, sessionID)
	if err != nil {
		return clientHost{}, err
	}
	if route.chief {
		_, _ = fmt.Fprintf(out, "Session %s runs in the chief host; attaching there.\n", sessionID)
		chief := base
		chief.chief = &chiefSpawn{herdrPane: os.Getenv("HERDR_PANE_ID")}
		ensure := func(ctx context.Context) (api.Endpoint, error) { return ensureChiefHost(ctx, chief) }
		return clientHost{key: hosts.ChiefKey, first: ensure, again: ensure}, nil
	}
	holder := route.holder
	if !route.held || holder.Key == plain.key {
		return plain, nil
	}
	if holder.Executable != base.executable {
		return clientHost{}, fmt.Errorf("session %s runs in a host started by %s, not this executable (%s); attach with that build, or stop its host with anvil hosts stop %s",
			sessionID, holder.Executable, base.executable, holder.Key)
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

type sessionRoute struct {
	holder  api.Endpoint
	held    bool
	chief   bool
	session session.Session
}

func routeSession(ctx context.Context, runDir, sessionID string) (sessionRoute, error) {
	if ep, ok := hostHoldingSession(runDir, sessionID); ok {
		return sessionRoute{holder: ep, held: true, chief: ep.Key == hosts.ChiefKey}, nil
	}
	conn, err := db.ConnectGlobal(ctx)
	if err != nil {
		return sessionRoute{}, err
	}
	defer func() { _ = db.ReleaseGlobal() }()
	sessions := session.NewService(db.New(conn), conn)
	sess, err := findSession(ctx, sessions, sessionID)
	if err != nil {
		return sessionRoute{}, err
	}
	if ep, ok := hostHoldingSession(runDir, sess.ID); ok {
		return sessionRoute{holder: ep, held: true, chief: ep.Key == hosts.ChiefKey, session: sess}, nil
	}
	chief, err := runsUnderChief(ctx, sessions, sess.ID)
	if err != nil {
		return sessionRoute{}, err
	}
	return sessionRoute{chief: chief, session: sess}, nil
}

func runsUnderChief(ctx context.Context, sessions session.Service, sessionID string) (bool, error) {
	chiefID, err := sessions.ChiefSessionID(ctx)
	if err != nil {
		return false, fmt.Errorf("check whether session %s is the chief's: %w", sessionID, err)
	}
	if chiefID == sessionID {
		return true, nil
	}
	_, lead, err := sessions.GetLead(ctx, sessionID)
	if err != nil {
		return false, fmt.Errorf("check whether session %s is a lead's: %w", sessionID, err)
	}
	return lead, nil
}
