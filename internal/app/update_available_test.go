package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	tea "charm.land/bubbletea/v2"

	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/update"
)

type latestRelease string

func (r latestRelease) Latest(context.Context) (*update.Release, error) {
	return &update.Release{TagName: string(r)}, nil
}

func TestAnUpdateCheckRemembersTheNewerRelease(t *testing.T) {
	t.Parallel()
	app := &App{events: pubsub.NewBroker[tea.Msg]()}
	_, ok := app.UpdateAvailable()
	require.False(t, ok)

	app.checkForUpdates(t.Context(), latestRelease("v99.0.0"))

	got, ok := app.UpdateAvailable()
	require.True(t, ok)
	require.Equal(t, "99.0.0", got.LatestVersion)
}
