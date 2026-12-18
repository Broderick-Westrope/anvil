package remote_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/stretchr/testify/require"
)

func TestHostReloadAsksTheHostToRestartOnceConfirmed(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("instance.reload", map[string]any{})
	w := attach(t, f)

	require.True(t, w.ReloadsHost())
	require.NoError(t, w.HostReload(t.Context()))

	require.Equal(t, []map[string]any{{"confirmed": true}}, f.callsTo("instance.reload"))
}

func TestHostReloadPassesOnTheHostsRefusal(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.mu.Lock()
	f.errs["instance.reload"] = &api.Error{Reason: api.ReasonPreflightFailed, Message: "new binary failed its check: exit status 1"}
	f.mu.Unlock()

	err := attach(t, f).HostReload(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonPreflightFailed, wire.Reason)
}
