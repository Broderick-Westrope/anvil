package remote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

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
