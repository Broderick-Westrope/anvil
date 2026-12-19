package remote_test

import (
	"bytes"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

func TestSettingModesBeforeTheStreamStartsDoesntWaitForIt(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.respondAt("modes.set", "e.5", nil)
	w := attach(t, f)
	start := time.Now()

	w.PermissionSetYoloLevel(config.YoloFull)
	w.PermissionSetBouncerMode(permission.BouncerEnforce)

	require.Less(t, time.Since(start), time.Second)
	require.Len(t, f.callsTo("modes.set"), 2)
}

func TestModesTheHostRefusesAreLogged(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	f := newFakeServer(t)
	f.errs["modes.set"] = &api.Error{Reason: api.ReasonForbidden, Message: "agents can't change modes"}
	w := attach(t, f)

	w.PermissionSetYoloLevel(config.YoloFull)

	require.Contains(t, logs.String(), "Failed to set the host's modes")
	require.Contains(t, logs.String(), "agents can't change modes")
}
