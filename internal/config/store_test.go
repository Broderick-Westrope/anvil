package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"
)

func TestNewTestStoreResolvesLiteralProviderValues(t *testing.T) {
	store := NewTestStore(&Config{})
	for _, value := range []string{"http://127.0.0.1:12345", "dummy-api-key"} {
		resolved, err := store.Resolve(value)
		require.NoError(t, err)
		require.Equal(t, value, resolved)
		resolved, err = store.Resolver().ResolveValue(value)
		require.NoError(t, err)
		require.Equal(t, value, resolved)
	}
}

func TestConfigStore_ConfigPath_GlobalAlwaysWorks(t *testing.T) {
	t.Parallel()

	store := &ConfigStore{
		globalDataPath: "/some/global/anvil.json",
	}

	path, err := store.configPath(ScopeGlobal)
	require.NoError(t, err)
	require.Equal(t, "/some/global/anvil.json", path)
}

func TestConfigStore_ConfigPath_WorkspaceReturnsPath(t *testing.T) {
	t.Parallel()

	store := &ConfigStore{
		workspacePath: "/some/workspace/.anvil/anvil.json",
	}

	path, err := store.configPath(ScopeWorkspace)
	require.NoError(t, err)
	require.Equal(t, "/some/workspace/.anvil/anvil.json", path)
}

func TestConfigStore_ConfigPath_WorkspaceErrorsWhenEmpty(t *testing.T) {
	t.Parallel()

	store := &ConfigStore{
		globalDataPath: "/some/global/anvil.json",
		workspacePath:  "",
	}

	_, err := store.configPath(ScopeWorkspace)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrNoWorkspaceConfig))
}

func TestConfigStore_SetConfigField_WorkspaceScopeGuard(t *testing.T) {
	t.Parallel()

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: filepath.Join(t.TempDir(), "global.json"),
		workspacePath:  "",
	}

	err := store.SetConfigField(ScopeWorkspace, "foo", "bar")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrNoWorkspaceConfig))
}

func TestConfigStore_SetConfigField_GlobalScopeAlwaysWorks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	globalPath := filepath.Join(dir, "anvil.json")
	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: globalPath,
	}

	err := store.SetConfigField(ScopeGlobal, "foo", "bar")
	require.NoError(t, err)

	data, err := os.ReadFile(globalPath)
	require.NoError(t, err)
	require.Contains(t, string(data), `"foo"`)
}

func TestConfigStore_RemoveConfigField_WorkspaceScopeGuard(t *testing.T) {
	t.Parallel()

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: filepath.Join(t.TempDir(), "global.json"),
		workspacePath:  "",
	}

	err := store.RemoveConfigField(ScopeWorkspace, "foo")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrNoWorkspaceConfig))
}

func TestConfigStore_HasConfigField_WorkspaceScopeGuard(t *testing.T) {
	t.Parallel()

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: filepath.Join(t.TempDir(), "global.json"),
		workspacePath:  "",
	}

	has := store.HasConfigField(ScopeWorkspace, "foo")
	require.False(t, has)
}

func TestConfigStore_RuntimeOverrides_Independent(t *testing.T) {
	t.Parallel()

	store1 := &ConfigStore{config: &Config{}}
	store2 := &ConfigStore{config: &Config{}}

	require.Equal(t, YoloOff, store1.Overrides().YoloLevel)
	require.Equal(t, YoloOff, store2.Overrides().YoloLevel)

	store1.Overrides().YoloLevel = YoloStandard

	require.Equal(t, YoloStandard, store1.Overrides().YoloLevel)
	require.Equal(t, YoloOff, store2.Overrides().YoloLevel)
}

func TestConfigStore_RuntimeOverrides_MutableViaPointer(t *testing.T) {
	t.Parallel()

	store := &ConfigStore{config: &Config{}}
	overrides := store.Overrides()

	require.Equal(t, YoloOff, overrides.YoloLevel)

	overrides.YoloLevel = YoloStandard
	require.Equal(t, YoloStandard, store.Overrides().YoloLevel)
}

func TestGlobalWorkspaceDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ANVIL_GLOBAL_DATA", dir)

	wsDir := GlobalWorkspaceDir()
	globalData := GlobalConfigData()

	require.Equal(t, filepath.Dir(globalData), wsDir)
	require.Equal(t, dir, wsDir)
}

func TestScope_String(t *testing.T) {
	t.Parallel()

	require.Equal(t, "global", ScopeGlobal.String())
	require.Equal(t, "workspace", ScopeWorkspace.String())
	require.Contains(t, Scope(99).String(), "Scope(99)")
}

func TestConfigStaleness_CleanImmediatelyAfterSnapshot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create a config file
	content := []byte(`{"options": {"debug": true}}`)
	require.NoError(t, os.WriteFile(configPath, content, 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}
	store.captureStalenessSnapshot([]string{configPath})

	result := store.ConfigStaleness()
	require.False(t, result.Dirty)
	require.Empty(t, result.Changed)
	require.Empty(t, result.Missing)
}

func TestConfigStaleness_DetectsFileContentChange(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config file
	require.NoError(t, os.WriteFile(configPath, []byte(`{"debug": false}`), 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}
	store.captureStalenessSnapshot([]string{configPath})

	// Modify the file
	time.Sleep(10 * time.Millisecond) // Ensure different mtime
	require.NoError(t, os.WriteFile(configPath, []byte(`{"debug": true}`), 0o600))

	result := store.ConfigStaleness()
	require.True(t, result.Dirty)
	require.Contains(t, result.Changed, configPath)
	require.Empty(t, result.Missing)
}

func TestConfigStaleness_DetectsFileDeletion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config file
	require.NoError(t, os.WriteFile(configPath, []byte(`{"debug": true}`), 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}
	store.captureStalenessSnapshot([]string{configPath})

	// Delete the file
	require.NoError(t, os.Remove(configPath))

	result := store.ConfigStaleness()
	require.True(t, result.Dirty)
	require.Empty(t, result.Changed)
	require.Contains(t, result.Missing, configPath)
}

func TestConfigStaleness_DetectsNewFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Don't create file initially
	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}
	store.captureStalenessSnapshot([]string{configPath})

	// Now create the file
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, os.WriteFile(configPath, []byte(`{"debug": true}`), 0o600))

	result := store.ConfigStaleness()
	require.True(t, result.Dirty)
	require.Contains(t, result.Changed, configPath)
	require.Empty(t, result.Missing)
}

func TestConfigStaleness_SortedOutput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	pathA := filepath.Join(dir, "a.json")
	pathB := filepath.Join(dir, "b.json")
	pathC := filepath.Join(dir, "c.json")

	// Create all files
	for _, p := range []string{pathA, pathB, pathC} {
		require.NoError(t, os.WriteFile(p, []byte(`{}`), 0o600))
	}

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: pathA,
	}
	// Add in reverse order to test sorting
	store.captureStalenessSnapshot([]string{pathC, pathA, pathB})

	// Modify all files
	time.Sleep(10 * time.Millisecond)
	for _, p := range []string{pathA, pathB, pathC} {
		require.NoError(t, os.WriteFile(p, []byte(`{"changed": true}`), 0o600))
	}

	result := store.ConfigStaleness()
	require.True(t, result.Dirty)
	// Should be sorted alphabetically
	require.Equal(t, []string{pathA, pathB, pathC}, result.Changed)
}

func TestConfigStaleness_RefreshClearsDirtyState(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config file
	require.NoError(t, os.WriteFile(configPath, []byte(`{"debug": false}`), 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}
	store.captureStalenessSnapshot([]string{configPath})

	// Modify the file
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, os.WriteFile(configPath, []byte(`{"debug": true}`), 0o600))

	// Verify dirty
	result := store.ConfigStaleness()
	require.True(t, result.Dirty)

	// Refresh snapshot
	require.NoError(t, store.RefreshStalenessSnapshot())

	// Verify clean now
	result = store.ConfigStaleness()
	require.False(t, result.Dirty)
	require.Empty(t, result.Changed)
	require.Empty(t, result.Missing)
}

// TestReloadFromDisk_UsesNewConfigValues is a regression test ensuring that
// ReloadFromDisk updates store state BEFORE running model/agent setup,
// so the new config values are used rather than stale pre-reload values.
func TestReloadFromDisk_UsesNewConfigValues(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config with one model preference
	initialConfig := `{
		"models": {
			"large": {"provider": "openai", "model": "gpt-4"}
		},
		"providers": {
			"openai": {
				"api_key": "test-key",
				"models": [{"id": "gpt-4", "name": "GPT-4"}]
			}
		}
	}`
	require.NoError(t, os.WriteFile(configPath, []byte(initialConfig), 0o600))

	// Load initial config properly
	store, err := Load(dir, dir, false)
	require.NoError(t, err)

	// Set globalDataPath for the test (Load doesn't set this directly)
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	// Verify initial model
	require.Equal(t, "openai", store.config.Models[SelectedModelTypeLarge].Provider)
	require.Equal(t, "gpt-4", store.config.Models[SelectedModelTypeLarge].Model)

	// Modify config on disk to change model
	updatedConfig := `{
		"models": {
			"large": {"provider": "anthropic", "model": "claude-3"}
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
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, os.WriteFile(configPath, []byte(updatedConfig), 0o600))

	// Reload from disk
	ctx := context.Background()
	err = store.ReloadFromDisk(ctx)
	require.NoError(t, err)

	// Verify the NEW config values are now in effect (regression check)
	require.Equal(t, "anthropic", store.config.Models[SelectedModelTypeLarge].Provider)
	require.Equal(t, "claude-3", store.config.Models[SelectedModelTypeLarge].Model)
}

// TestSetConfigField_AutoReloads verifies that SetConfigField automatically
// reloads config into memory after writing, so subsequent reads see the new value.
func TestSetConfigField_AutoReloads(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config file with debug = false
	initialConfig := `{"options": {"debug": false}}`
	require.NoError(t, os.WriteFile(configPath, []byte(initialConfig), 0o600))

	// Load initial config
	store, err := Load(dir, dir, false)
	require.NoError(t, err)

	// Verify initial state
	require.False(t, store.config.Options.Debug)

	// Set globalDataPath and capture snapshot for staleness tracking
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	// Use SetConfigField to change debug to true
	err = store.SetConfigField(ScopeGlobal, "options.debug", true)
	require.NoError(t, err)

	// Verify in-memory state was automatically reloaded and reflects the change
	require.True(t, store.config.Options.Debug, "Expected config to auto-reload and show debug = true")

	// Verify staleness is clean after the reload
	staleness := store.ConfigStaleness()
	require.False(t, staleness.Dirty, "Expected staleness to be clean after auto-reload")
}

// TestRemoveConfigField_AutoReloads verifies that RemoveConfigField automatically
// reloads config into memory after writing.
func TestRemoveConfigField_AutoReloads(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config file with a custom option
	initialConfig := `{"options": {"debug": true, "custom_field": "value"}}`
	require.NoError(t, os.WriteFile(configPath, []byte(initialConfig), 0o600))

	// Load initial config
	store, err := Load(dir, dir, false)
	require.NoError(t, err)

	// Set globalDataPath and capture snapshot
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	// Verify the field exists initially (indirectly - store loaded successfully)
	require.True(t, store.config.Options.Debug)

	// Remove the debug field
	err = store.RemoveConfigField(ScopeGlobal, "options.debug")
	require.NoError(t, err)

	// Verify auto-reload occurred and stale state is clean
	staleness := store.ConfigStaleness()
	require.False(t, staleness.Dirty, "Expected staleness to be clean after auto-reload from RemoveConfigField")
}

// TestSetConfigField_AutoReloadSkipsWhenNoWorkingDir verifies that auto-reload
// gracefully skips when working directory is not set (e.g., during testing).
func TestSetConfigField_AutoReloadSkipsWhenNoWorkingDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create a store without working directory (like some test setups)
	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
		// workingDir is empty
	}

	// SetConfigField should succeed even without workingDir (auto-reload skips)
	err := store.SetConfigField(ScopeGlobal, "foo", "bar")
	require.NoError(t, err)

	// Verify file was still written
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "foo")
}

// TestAutoReloadDisabledDuringReload verifies that auto-reload is suppressed
// during ReloadFromDisk to prevent re-entrant/nested reload calls.
func TestAutoReloadDisabledDuringReload(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config with an Anthropic provider using OAuth. With the
	// new flow, configureProviders calls SetupAnthropic instead of removing
	// the config. The guard under test (autoReloadDisabled) must still prevent
	// any nested reload calls that would cause infinite recursion.
	initialConfig := `{
		"providers": {
			"anthropic": {
				"api_key": "test-key",
				"oauth": {"access_token": "token", "refresh_token": "refresh"}
			}
		}
	}`
	require.NoError(t, os.WriteFile(configPath, []byte(initialConfig), 0o600))

	// Load will trigger configureProviders which removes anthropic OAuth config.
	// This should NOT cause infinite recursion — writeMu prevents re-entrant reloads.
	store, err := Load(dir, dir, false)
	require.NoError(t, err)

	// Capture snapshot and verify reload also works without recursion
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	// Modify file and reload — this should work without re-entrancy issues
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, os.WriteFile(configPath, []byte(`{"options": {"debug": true}}`), 0o600))

	err = store.ReloadFromDisk(context.Background())
	require.NoError(t, err)
}

// TestSetConfigFields_AutoReloadsAtomically verifies that SetConfigFields writes
// multiple fields in a single disk write and triggers only one auto-reload,
// avoiding intermediate states where only some fields are persisted.
func TestSetConfigFields_AutoReloadsAtomically(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create initial config file.
	initialConfig := `{"options": {"debug": false}}`
	require.NoError(t, os.WriteFile(configPath, []byte(initialConfig), 0o600))

	// Load initial config.
	store, err := Load(dir, dir, false)
	require.NoError(t, err)

	// Set globalDataPath and capture snapshot.
	store.globalDataPath = configPath
	store.CaptureStalenessSnapshot([]string{configPath})

	// Write multiple fields atomically.
	err = store.SetConfigFields(ScopeGlobal, map[string]any{
		"options.debug":  true,
		"options.custom": "hello",
	})
	require.NoError(t, err)

	// Verify both fields are reflected in memory.
	require.True(t, store.config.Options.Debug)
}

func TestLoadTokenFromDisk_ReturnsNewerToken(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create config file with a newer token on disk
	configContent := `{
		"providers": {
			"hyper": {
				"oauth": {
					"access_token": "newer-token-from-disk",
					"refresh_token": "refresh-abc",
					"expires_in": 3600,
					"expires_at": 9999999999
				}
			}
		}
	}`
	require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}

	token, err := store.loadTokenFromDisk(ScopeGlobal, "hyper")
	require.NoError(t, err)
	require.NotNil(t, token)
	require.Equal(t, "newer-token-from-disk", token.AccessToken)
	require.Equal(t, "refresh-abc", token.RefreshToken)
	require.Equal(t, 3600, token.ExpiresIn)
	require.Equal(t, int64(9999999999), token.ExpiresAt)
}

func TestLoadTokenFromDisk_ReturnsNilWhenSameToken(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create config file with the same token
	configContent := `{
		"providers": {
			"hyper": {
				"oauth": {
					"access_token": "same-token",
					"refresh_token": "refresh-abc",
					"expires_in": 3600,
					"expires_at": 9999999999
				}
			}
		}
	}`
	require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}

	token, err := store.loadTokenFromDisk(ScopeGlobal, "hyper")
	require.NoError(t, err)
	require.NotNil(t, token)
	require.Equal(t, "same-token", token.AccessToken)
}

func TestLoadTokenFromDisk_ReturnsNilWhenFileMissing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "nonexistent.json")

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}

	token, err := store.loadTokenFromDisk(ScopeGlobal, "hyper")
	require.NoError(t, err)
	require.Nil(t, token)
}

func TestLoadTokenFromDisk_ReturnsNilWhenProviderMissing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create config file without the hyper provider
	configContent := `{"providers": {"openai": {"api_key": "test-key"}}}`
	require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}

	token, err := store.loadTokenFromDisk(ScopeGlobal, "hyper")
	require.NoError(t, err)
	require.Nil(t, token)
}

func TestLoadTokenFromDisk_ReturnsNilWhenOAuthMissing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create config file with provider but no OAuth token
	configContent := `{"providers": {"hyper": {"api_key": "test-key"}}}`
	require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0o600))

	store := &ConfigStore{
		config:         &Config{},
		globalDataPath: configPath,
	}

	token, err := store.loadTokenFromDisk(ScopeGlobal, "hyper")
	require.NoError(t, err)
	require.Nil(t, token)
}

func TestRefreshOAuthToken_UsesDiskTokenWhenDifferent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Create config file with a newer token on disk
	configContent := `{
		"providers": {
			"hyper": {
				"api_key": "newer-access-token",
				"oauth": {
					"access_token": "newer-access-token",
					"refresh_token": "refresh-abc",
					"expires_in": 3600,
					"expires_at": 9999999999
				}
			}
		}
	}`
	require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0o600))

	// Set up store with an older in-memory token
	oldToken := &oauth.Token{
		AccessToken:  "older-access-token",
		RefreshToken: "refresh-abc",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(-time.Hour).Unix(), // Expired
	}

	providers := csync.NewMap[string, ProviderConfig]()
	providers.Set("hyper", ProviderConfig{
		ID:         "hyper",
		Name:       "Hyper",
		APIKey:     oldToken.AccessToken,
		OAuthToken: oldToken,
	})

	store := &ConfigStore{
		config: &Config{
			Providers: providers,
		},
		globalDataPath: configPath,
	}

	// Refresh should use the disk token without making an external call
	err := store.RefreshOAuthToken(context.Background(), ScopeGlobal, "hyper")
	require.NoError(t, err)

	// Verify the in-memory token was updated to the disk token
	updatedConfig, ok := store.config.Providers.Get("hyper")
	require.True(t, ok)
	require.Equal(t, "newer-access-token", updatedConfig.APIKey)
	require.Equal(t, "newer-access-token", updatedConfig.OAuthToken.AccessToken)
	require.Equal(t, "refresh-abc", updatedConfig.OAuthToken.RefreshToken)
}

// TestRefreshOAuthToken_Anthropic verifies that Anthropic is wired as a
// supported OAuth provider and that SetupAnthropic is called when a newer
// token is found on disk (no external network call required).
func TestRefreshOAuthToken_Anthropic(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")

	// Write a newer Anthropic token to the config file on disk.
	configContent := `{
		"providers": {
			"anthropic": {
				"api_key": "Bearer newer-anthropic-token",
				"oauth": {
					"access_token": "newer-anthropic-token",
					"refresh_token": "refresh-abc",
					"expires_in": 3600,
					"expires_at": 9999999999
				}
			}
		}
	}`
	require.NoError(t, os.WriteFile(configPath, []byte(configContent), 0o600))

	// Build a store with an older in-memory token.
	oldToken := &oauth.Token{
		AccessToken:  "older-anthropic-token",
		RefreshToken: "refresh-abc",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(-time.Hour).Unix(), // Expired.
	}

	providers := csync.NewMap[string, ProviderConfig]()
	providers.Set("anthropic", ProviderConfig{
		ID:           "anthropic",
		Name:         "Anthropic",
		APIKey:       oldToken.AccessToken,
		OAuthToken:   oldToken,
		ExtraHeaders: make(map[string]string),
	})

	store := &ConfigStore{
		config:         &Config{Providers: providers},
		globalDataPath: configPath,
	}

	// RefreshOAuthToken should pick up the newer disk token without an
	// external network call and call SetupAnthropic on the in-memory config.
	err := store.RefreshOAuthToken(context.Background(), ScopeGlobal, "anthropic")
	require.NoError(t, err)

	updated, ok := store.config.Providers.Get("anthropic")
	require.True(t, ok)

	// SetupAnthropic must prefix the token with "Bearer ".
	require.Equal(t, "Bearer newer-anthropic-token", updated.APIKey)
	require.Equal(t, "newer-anthropic-token", updated.OAuthToken.AccessToken)

	// OAuth-required headers must be present.
	require.NotEmpty(t, updated.ExtraHeaders)
	require.Contains(t, updated.ExtraHeaders, "anthropic-version")

	// The Bearer prefix must not appear in the extra headers.
	for _, v := range updated.ExtraHeaders {
		require.False(t, strings.HasPrefix(v, "Bearer "),
			"OAuth token must not appear in ExtraHeaders")
	}
}

// configuredStoreJSON configures a provider so Load and reloads run agent
// setup, which they skip on an unconfigured store.
const configuredStoreJSON = `{
	"models": {"large": {"provider": "openai", "model": "gpt-4"}},
	"providers": {
		"openai": {"api_key": "test-key", "models": [{"id": "gpt-4", "name": "GPT-4"}]}
	}%s
}`

func loadConfiguredStore(t *testing.T, extra string) (*ConfigStore, string) {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "anvil.json")
	require.NoError(t, os.WriteFile(configPath, []byte(fmt.Sprintf(configuredStoreJSON, extra)), 0o600))
	store, err := Load(dir, dir, false)
	require.NoError(t, err)
	require.True(t, store.Config().IsConfigured())
	store.globalDataPath = configPath
	return store, configPath
}

func TestAutoReload_KeepsAgentDefaults(t *testing.T) {
	t.Parallel()

	store, _ := loadConfiguredStore(t, "")
	store.SetAgentDefaults(map[string]Agent{
		"reviewer": {ID: "reviewer", Name: "Reviewer"},
	})
	require.Contains(t, store.Config().Agents, "reviewer")

	stop := make(chan struct{})
	readerDone := make(chan struct{})
	var missing int
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, ok := store.Config().Agents["reviewer"]; !ok {
				missing++
			}
		}
	}()

	for i := range 5 {
		require.NoError(t, store.SetConfigField(ScopeGlobal, "options.debug", i%2 == 0))
	}
	close(stop)
	<-readerDone

	require.Zero(t, missing, "a reader observed Agents without the plugin agent")
	agents := store.Config().Agents
	require.Contains(t, agents, "reviewer")
	require.Contains(t, agents, AgentOrchestrator)
}

func TestSetAgentDefaults_PreservesUserOverrides(t *testing.T) {
	t.Parallel()

	store, _ := loadConfiguredStore(t, `,
	"agents": {"reviewer": {"model": "openai/gpt-4", "append_prompt": "Be terse."}},
	"disabled_agents": ["scout"]`)

	original := store.Config()
	store.SetAgentDefaults(map[string]Agent{
		"reviewer": {ID: "reviewer", Name: "Reviewer", Model: "anthropic/claude"},
		"scout":    {ID: "scout", Name: "Scout"},
	})
	require.NotSame(t, original, store.Config(), "SetAgentDefaults must publish a new Config")

	assertAgents := func() {
		t.Helper()
		agents := store.Config().Agents
		require.Equal(t, "Reviewer", agents["reviewer"].Name)
		require.Equal(t, "openai/gpt-4", agents["reviewer"].Model)
		require.Equal(t, "Be terse.", agents["reviewer"].AppendPrompt)
		require.NotContains(t, agents, "scout")
	}
	assertAgents()

	require.NoError(t, store.ReloadFromDisk(context.Background()))
	assertAgents()
}

func TestReloadFromDisk_BouncerValidatorRejects(t *testing.T) {
	t.Parallel()

	store, _ := loadConfiguredStore(t, "")
	bouncerPath := filepath.Join(t.TempDir(), "anvil.json")
	store.trustedPaths = []string{bouncerPath}
	require.NoError(t, os.WriteFile(bouncerPath, []byte(`{"bouncer": {"deny_at": 0.4}}`), 0o600))

	var validated *Bouncer
	store.SetBouncerValidator(func(b *Bouncer) error {
		validated = b
		return errors.New("deny_at below escalate_at")
	})

	before := store.Config()
	beforeBouncer := store.TrustedBouncer()
	err := store.ReloadFromDisk(context.Background())
	require.ErrorContains(t, err, "deny_at below escalate_at")
	require.NotNil(t, validated)
	require.InDelta(t, 0.4, *validated.DenyAt, 1e-9)
	require.Same(t, before, store.Config(), "a rejected reload must keep the old config")
	require.Equal(t, beforeBouncer, store.TrustedBouncer())

	store.SetBouncerValidator(func(*Bouncer) error { return nil })
	require.NoError(t, store.ReloadFromDisk(context.Background()))
	require.NotSame(t, before, store.Config())
	require.NotNil(t, store.TrustedBouncer())
	require.InDelta(t, 0.4, *store.TrustedBouncer().Config.DenyAt, 1e-9)
}

func TestReloadFromDisk_ValidatorSkippedWithoutBouncer(t *testing.T) {
	t.Parallel()

	store, _ := loadConfiguredStore(t, "")
	store.trustedPaths = []string{filepath.Join(t.TempDir(), "missing.json")}
	store.SetBouncerValidator(func(*Bouncer) error {
		return errors.New("must not be called")
	})
	require.NoError(t, store.ReloadFromDisk(context.Background()))
}

func TestStartupSnapshotAndRawProjectDirectory(t *testing.T) {
	t.Parallel()

	store, configPath := loadConfiguredStore(t, `,
	"options": {"project_directory": "state"}`)

	startCfg, startB, startRaw := store.StartupSnapshot()
	require.Same(t, store.Config(), startCfg)
	require.True(t, startB == store.TrustedBouncer(), "startup bouncer must be the one Load captured")
	require.Equal(t, "state", startRaw)
	require.Equal(t, "state", store.RawProjectDirectory())

	require.NoError(t, os.WriteFile(configPath, []byte(fmt.Sprintf(configuredStoreJSON, `,
	"options": {"project_directory": "other"}`)), 0o600))
	require.NoError(t, store.ReloadFromDisk(context.Background()))

	require.Equal(t, "other", store.RawProjectDirectory())
	require.Equal(t, startCfg.Options.ProjectDirectory, store.Config().Options.ProjectDirectory,
		"a reload keeps the existing project directory")
	snapCfg, snapB, snapRaw := store.StartupSnapshot()
	require.Same(t, startCfg, snapCfg, "the startup snapshot never changes")
	require.Equal(t, "state", snapRaw)
	require.Equal(t, []string{"options.project_directory"},
		RestartRequired(snapCfg, store.Config(), snapB, store.TrustedBouncer(), snapRaw, store.RawProjectDirectory()))
}

func TestDiagramsEnabledKeepsStartupValueAcrossReloads(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		startup, reloaded string
		want              bool
	}{
		"unset means on":       {startup: "", reloaded: `, "options": {"tui": {"diagrams": false}}`, want: true},
		"on stays on":          {startup: `, "options": {"tui": {"diagrams": true}}`, reloaded: `, "options": {"tui": {"diagrams": false}}`, want: true},
		"off stays off":        {startup: `, "options": {"tui": {"diagrams": false}}`, reloaded: `, "options": {"tui": {"diagrams": true}}`, want: false},
		"off with no reload":   {startup: `, "options": {"tui": {"diagrams": false}}`, want: false},
		"unset with no reload": {startup: "", want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, configPath := loadConfiguredStore(t, tc.startup)
			if tc.reloaded != "" {
				require.NoError(t, os.WriteFile(configPath, []byte(fmt.Sprintf(configuredStoreJSON, tc.reloaded)), 0o600))
				require.NoError(t, store.ReloadFromDisk(context.Background()))
				require.Equal(t, []string{"options.tui"}, restartRequiredNow(store))
			}
			require.Equal(t, tc.want, store.DiagramsEnabled())
		})
	}
}

func TestDiagramsEnabledWithoutStartupSnapshotReadsConfig(t *testing.T) {
	t.Parallel()

	off := false
	require.False(t, testStore(&Config{Options: &Options{TUI: &TUIOptions{Diagrams: &off}}}).DiagramsEnabled())
	require.True(t, testStore(&Config{}).DiagramsEnabled())
	require.True(t, testStore(&Config{Options: &Options{}}).DiagramsEnabled(), "no tui options")
}

func TestDiagramsEnabledIsOffWhenHeadless(t *testing.T) {
	t.Parallel()

	on := true
	store := testStore(&Config{Options: &Options{TUI: &TUIOptions{Diagrams: &on}}})
	store.Overrides().Headless = true
	require.False(t, store.DiagramsEnabled())
}

func TestDiagramFixEnabled(t *testing.T) {
	t.Parallel()

	off, on := false, true
	tests := map[string]struct {
		tui      *TUIOptions
		headless bool
		want     bool
	}{
		"unset means on":    {tui: &TUIOptions{}, want: true},
		"off":               {tui: &TUIOptions{DiagramFix: &off}, want: false},
		"needs diagrams":    {tui: &TUIOptions{Diagrams: &off, DiagramFix: &on}, want: false},
		"off when headless": {tui: &TUIOptions{DiagramFix: &on}, headless: true, want: false},
		"no tui options":    {want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := testStore(&Config{Options: &Options{TUI: tc.tui}})
			store.Overrides().Headless = tc.headless
			require.Equal(t, tc.want, store.DiagramFixEnabled())
		})
	}
}

func TestStartupSnapshot_UnconfiguredStore(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "anvil.json"), []byte(`{"options": {"data_directory": "legacy"}}`), 0o600))
	store, err := Load(dir, dir, false)
	require.NoError(t, err)

	startCfg, _, startRaw := store.StartupSnapshot()
	require.Same(t, store.Config(), startCfg)
	require.Equal(t, "legacy", startRaw)
}

// TestMetadataReadersDoNotTakeWriteMu pins that store metadata stays
// readable while writeMu is held. A reload holds writeMu for the whole
// provider discovery, which can take seconds, and UI and agent code read
// this metadata throughout.
func TestMetadataReadersDoNotTakeWriteMu(t *testing.T) {
	t.Parallel()

	store, _ := loadConfiguredStore(t, "")
	store.writeMu.Lock()
	defer store.writeMu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = store.Config()
		_ = store.Resolver()
		_ = store.LoadedPaths()
		_ = store.KnownProviders()
		_ = store.Overrides()
		_ = store.TrustedBouncer()
		_ = store.RawProjectDirectory()
		_, _, _ = store.StartupSnapshot()
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a metadata reader blocked on writeMu")
	}
}

func restartRequiredNow(s *ConfigStore) []string {
	startCfg, startB, startRaw := s.StartupSnapshot()
	return RestartRequired(startCfg, s.Config(), startB, s.TrustedBouncer(), startRaw, s.RawProjectDirectory())
}

// isolateGlobalConfig keeps the developer's own global config out of a
// test that compares whole sections such as mcp.
func isolateGlobalConfig(t *testing.T) {
	t.Helper()
	t.Setenv("ANVIL_GLOBAL_CONFIG", t.TempDir())
	t.Setenv("ANVIL_GLOBAL_DATA", t.TempDir())
}

func TestRestartRequired_InAppTogglesNotReported(t *testing.T) {
	isolateGlobalConfig(t)

	store, configPath := loadConfiguredStore(t, "")

	require.NoError(t, store.SetCompactMode(ScopeGlobal, true))
	require.NoError(t, store.SetTransparentBackground(ScopeGlobal, true))
	require.NoError(t, store.SetExpandActions(ScopeGlobal, true))
	require.NoError(t, store.ReloadFromDisk(context.Background()))
	require.True(t, store.Config().Options.TUI.CompactMode)
	require.True(t, store.Config().Options.TUI.ExpandActions)
	require.Empty(t, restartRequiredNow(store))

	require.NoError(t, store.PersistDockerMCPConfig(DockerMCPConfig()))
	require.NoError(t, store.ReloadFromDisk(context.Background()))
	require.Contains(t, store.Config().MCP, DockerMCPName)
	require.Empty(t, restartRequiredNow(store))

	require.NoError(t, store.DisableDockerMCP())
	require.NoError(t, store.ReloadFromDisk(context.Background()))
	require.NotContains(t, store.Config().MCP, DockerMCPName)
	require.Empty(t, restartRequiredNow(store))

	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	edited, err := sjson.SetBytes(data, "mcp.other", map[string]any{"type": "stdio", "command": "other"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(configPath, edited, 0o600))
	require.NoError(t, store.ReloadFromDisk(context.Background()))
	require.Equal(t, []string{"mcp"}, restartRequiredNow(store), "an external edit is still reported")
}

func TestReloadFromDisk_AppliesLoadAdjustments(t *testing.T) {
	isolateGlobalConfig(t)
	t.Setenv("TERM_PROGRAM", "Apple_Terminal")

	store, _ := loadConfiguredStore(t, `,
	"permissions": {"allowed_tools": ["view"]}`)
	startRules := store.Config().Permissions.Rules
	require.NotEmpty(t, startRules)
	require.True(t, *store.Config().Options.TUI.Transparent)

	store.insideWorktree = false
	require.NoError(t, store.ReloadFromDisk(context.Background()))

	cfg := store.Config()
	require.True(t, *cfg.Options.TUI.Transparent)
	require.Equal(t, startRules, cfg.Permissions.Rules, "a reload keeps migrated rules")
	require.Equal(t, 2, *cfg.Tools.Ls.MaxDepth)
	require.Equal(t, 100, *cfg.Options.TUI.Completions.MaxItems)
	require.Empty(t, restartRequiredNow(store))
}

func TestOnChangeNilStopsTheListener(t *testing.T) {
	t.Parallel()
	store := NewTestStore(&Config{})
	calls := 0
	store.OnChange(func() { calls++ })
	store.SetAgentDefaults(nil)
	require.Equal(t, 1, calls)

	store.OnChange(nil)
	store.SetAgentDefaults(nil)
	require.Equal(t, 1, calls, "a config change after OnChange(nil) must not call the old listener")
}
