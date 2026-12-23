package config

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOwnGitHubOwners_UserConfigOnly(t *testing.T) {
	e := newBouncerEnv(t)
	e.writeGlobal(t, map[string]any{})
	writeConfig(t, e.dataDir, map[string]any{"options": map[string]any{"own_github_owners": []string{"octocat"}}})
	project := map[string]any{"options": map[string]any{"own_github_owners": []string{"ferryco"}}}
	writeConfig(t, e.projectDir, project)
	writeConfig(t, filepath.Join(e.projectDir, ".anvil"), project)

	store := e.mustLoad(t)
	require.Equal(t, []string{"octocat"}, store.Config().Options.OwnGitHubOwners)

	require.NoError(t, store.ReloadFromDisk(context.Background()))
	require.Equal(t, []string{"octocat"}, store.Config().Options.OwnGitHubOwners)
}

func TestOwnGitHubOwners_ProjectAloneCannotSet(t *testing.T) {
	e := newBouncerEnv(t)
	e.writeGlobal(t, map[string]any{})
	writeConfig(t, e.projectDir, map[string]any{"options": map[string]any{"own_github_owners": []string{"ferryco"}}})

	require.Empty(t, e.mustLoad(t).Config().Options.OwnGitHubOwners)
}

func TestOwnGitHubOwners_InvalidRejected(t *testing.T) {
	e := newBouncerEnv(t)
	e.writeGlobal(t, map[string]any{})
	writeConfig(t, e.dataDir, map[string]any{"options": map[string]any{"own_github_owners": "octocat"}})

	_, err := e.load(t)
	require.ErrorContains(t, err, "own_github_owners")
}
