package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// twoProviderConfig is a config file naming large as the given
// provider/model, with both providers available so either choice resolves.
func twoProviderConfig(provider, model string) string {
	return `{
		"models": {
			"large": {"provider": "` + provider + `", "model": "` + model + `"}
		},
		"providers": {
			"openai": {
				"api_key": "test-key",
				"models": [{"id": "gpt-4", "name": "GPT-4"}]
			},
			"anthropic": {
				"api_key": "test-key-2",
				"models": [{"id": "claude-3", "name": "Claude 3"}]
			}
		}
	}`
}

// TestModelSelectionSurvivesPeerWrite is a regression test for the model
// switching out from under the user when several Anvil instances share the
// global config file. A sibling instance selecting a different model must
// not change ours, even though an unrelated config write (a token refresh,
// for example) reloads the file we both write to.
func TestModelSelectionSurvivesPeerWrite(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	t.Setenv("ANVIL_GLOBAL_CONFIG", dir)
	t.Setenv("ANVIL_GLOBAL_DATA", dir)
	resetProviderState()
	t.Cleanup(resetProviderState)

	require.NoError(t, os.WriteFile(configPath, []byte(twoProviderConfig("openai", "gpt-4")), 0o600))

	store, err := Load(dir, dir, false)
	require.NoError(t, err)
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	// The user picks Claude in this instance.
	require.NoError(t, store.UpdatePreferredModel(ScopeGlobal, SelectedModelTypeLarge, SelectedModel{
		Provider: "anthropic",
		Model:    "claude-3",
	}))

	// A sibling instance then picks GPT-4 and writes it to the shared file.
	require.NoError(t, os.WriteFile(configPath, []byte(twoProviderConfig("openai", "gpt-4")), 0o600))

	// Any reload (here explicit; in practice triggered by an unrelated
	// write such as an OAuth token refresh) must leave our choice alone.
	require.NoError(t, store.ReloadFromDisk(context.Background()))

	large := store.Config().Models[SelectedModelTypeLarge]
	require.Equal(t, "anthropic", large.Provider)
	require.Equal(t, "claude-3", large.Model)
}

// TestModelSelectionYieldsToDiskWhenUnchosen verifies the other half of the
// rule: a model type this instance never selected still follows the config
// file, so external edits and `anvil login` defaults keep working.
func TestModelSelectionYieldsToDiskWhenUnchosen(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	t.Setenv("ANVIL_GLOBAL_CONFIG", dir)
	t.Setenv("ANVIL_GLOBAL_DATA", dir)
	resetProviderState()
	t.Cleanup(resetProviderState)

	require.NoError(t, os.WriteFile(configPath, []byte(twoProviderConfig("openai", "gpt-4")), 0o600))

	store, err := Load(dir, dir, false)
	require.NoError(t, err)
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	require.NoError(t, os.WriteFile(configPath, []byte(twoProviderConfig("anthropic", "claude-3")), 0o600))
	require.NoError(t, store.ReloadFromDisk(context.Background()))

	large := store.Config().Models[SelectedModelTypeLarge]
	require.Equal(t, "anthropic", large.Provider)
	require.Equal(t, "claude-3", large.Model)
}

// TestARestartedInstanceKeepsTheModelItChose: a model picked with ctrl+l is
// pinned in memory and outranks the config files, which may name another
// (a hand-written config does). A restart passes the pins to the new
// process, which must restore them over the files and keep them pinned.
func TestARestartedInstanceKeepsTheModelItChose(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	t.Setenv("ANVIL_GLOBAL_CONFIG", dir)
	t.Setenv("ANVIL_GLOBAL_DATA", dir)
	resetProviderState()
	t.Cleanup(resetProviderState)

	require.NoError(t, os.WriteFile(configPath, []byte(twoProviderConfig("openai", "gpt-4")), 0o600))
	before, err := Load(dir, dir, false)
	require.NoError(t, err)
	before.globalDataPath = configPath
	require.NoError(t, before.UpdatePreferredModel(ScopeGlobal, SelectedModelTypeLarge, SelectedModel{Provider: "anthropic", Model: "claude-3"}))
	passed := before.PinnedModels()
	// The files name GPT-4 again, as a hand-written config would.
	require.NoError(t, os.WriteFile(configPath, []byte(twoProviderConfig("openai", "gpt-4")), 0o600))

	after, err := Load(dir, dir, false)
	require.NoError(t, err)
	after.globalDataPath = configPath
	after.CaptureStalenessSnapshot([]string{configPath})
	require.Equal(t, "gpt-4", after.Config().Models[SelectedModelTypeLarge].Model, "without the pins the files win")
	after.RestorePinnedModels(passed)
	require.Equal(t, "claude-3", after.Config().Models[SelectedModelTypeLarge].Model, "restored before any reload")
	require.Equal(t, passed, after.PinnedModels(), "still pinned, so the next restart passes it on")
	require.NoError(t, after.ReloadFromDisk(context.Background()))

	large := after.Config().Models[SelectedModelTypeLarge]
	require.Equal(t, "anthropic", large.Provider)
	require.Equal(t, "claude-3", large.Model)
}

func TestRestorePinnedModelsSkipsAModelNoLongerAvailable(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	t.Setenv("ANVIL_GLOBAL_CONFIG", dir)
	t.Setenv("ANVIL_GLOBAL_DATA", dir)
	resetProviderState()
	t.Cleanup(resetProviderState)

	require.NoError(t, os.WriteFile(configPath, []byte(twoProviderConfig("openai", "gpt-4")), 0o600))
	store, err := Load(dir, dir, false)
	require.NoError(t, err)

	store.RestorePinnedModels(map[SelectedModelType]SelectedModel{
		SelectedModelTypeLarge: {Provider: "anthropic", Model: "retired"},
		SelectedModelTypeSmall: {Provider: "anthropic", Model: "claude-3"},
	})

	require.Equal(t, "gpt-4", store.Config().Models[SelectedModelTypeLarge].Model)
	require.Equal(t, "claude-3", store.Config().Models[SelectedModelTypeSmall].Model)
	require.Equal(t, map[SelectedModelType]SelectedModel{SelectedModelTypeSmall: {Provider: "anthropic", Model: "claude-3"}}, store.PinnedModels())
}
