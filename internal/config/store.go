package config

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/env"
	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	anthropicoauth "github.com/Broderick-Westrope/anvil/internal/oauth/anthropic"
	"github.com/Broderick-Westrope/anvil/internal/oauth/grok"
	"github.com/Broderick-Westrope/anvil/internal/oauth/openai"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"golang.org/x/sync/singleflight"
)

// refreshLockDeadline bounds how long RefreshOAuthToken waits for the
// per-provider cross-process refresh lock. It must exceed the token
// exchange HTTP timeout (30s) so that a peer mid-exchange is given time
// to finish and publish its result, which we then adopt instead of
// running our own exchange. Running our own would reuse an
// already-rotated refresh token and trip the provider's reuse detection,
// revoking the whole token family.
const refreshLockDeadline = 45 * time.Second

// credentialWriteLockDeadline bounds how long a credential write (e.g.
// storing the token from a fresh interactive login) waits for the
// per-provider refresh lock. It is deliberately shorter than
// refreshLockDeadline because a user is watching: if a peer is wedged we
// would rather write and risk a rare clobber than hang the UI.
const credentialWriteLockDeadline = 10 * time.Second

// fileSnapshot captures metadata about a config file at a point in time.
type fileSnapshot struct {
	Path    string
	Exists  bool
	Size    int64
	ModTime int64 // UnixNano
}

// RuntimeOverrides holds per-session settings that are never persisted to
// disk. They are applied on top of the loaded Config and survive only for
// the lifetime of the process (or workspace).
type RuntimeOverrides struct {
	YoloLevel YoloLevel
	// Headless is set for runs with no chat to draw diagrams in, such as
	// `anvil run`.
	Headless bool
	// ChiefSessionID is set when this process holds the chief lease
	// (`anvil --chief`): the session marked as the chief of staff. Empty
	// in every other process.
	ChiefSessionID string
	DirCheck       func() error
	InstanceID     string
	// Models records the model choices made in this instance, whether
	// persisted or not. They are reapplied after a config reload so that a
	// selection made here always outranks whatever the shared config file
	// happens to hold — see pinPreferredModelLocked.
	Models map[SelectedModelType]SelectedModel
}

// ConfigStore is the single entry point for all config access. It owns the
// pure-data Config, runtime state (working directory, resolver, known
// providers), and persistence to both global and workspace config files.
//
// mu serialises config file mutations that go through atomicWrite
// (SetConfigFields, RemoveConfigField) plus SetPermissionRule, preventing
// in-process writers from clobbering each other's read-modify-write
// cycles. Unlike upstream there is no cross-process flock here: atomic
// rename keeps readers from seeing a torn file, but two Anvil processes
// writing the same file can still lose an update.
//
// writeMu serialises every operation that produces a new in-memory Config:
// the typed copy-on-write mutators (SetCompactMode, UpdatePreferredModel,
// ...) and ReloadFromDisk. Typed mutators take Lock; autoReload takes
// TryLock so a write triggered re-entrantly during a reload would skip
// the nested reload instead of deadlocking (defensive: no reload path
// currently writes config fields). This is what lets published Configs
// be treated as immutable: a mutator clones, mutates the clone, and
// swaps it in under writeMu rather than mutating the live Config in
// place.
type ConfigStore struct {
	config *Config
	// onChange, when set, hears every swap of the active config.
	onChange           atomic.Pointer[func()]
	workingDir         string
	resolver           VariableResolver
	globalConfigPath   string   // ~/.config/anvil/anvil.json (user-maintained)
	globalDataPath     string   // ~/.local/share/anvil/anvil.json
	workspacePath      string   // .anvil/anvil.json
	loadedPaths        []string // config files that were successfully loaded
	knownProviders     []catwalk.Provider
	overrides          RuntimeOverrides
	trackedConfigPaths []string                // unique, normalized config file paths
	snapshots          map[string]fileSnapshot // path -> snapshot at last capture

	// trustedPaths are the user-level config files captured at the start
	// of Load, before any config-provided env could redirect
	// ANVIL_GLOBAL_CONFIG or ANVIL_GLOBAL_DATA. Reloads reuse them.
	trustedPaths []string
	// trustedBouncer is guarded by metaMu.
	trustedBouncer *TrustedBouncer

	// configMu guards the config pointer field against concurrent
	// readers (Config) and the writeMu-serialised swap (setConfig). It
	// protects the pointer word only; the pointed-to Config is treated
	// as immutable once published, since both reloads and typed mutators
	// build a fresh Config rather than mutating the live one.
	configMu sync.RWMutex

	mu      sync.Mutex // serialises config file writes and SetPermissionRule
	writeMu sync.Mutex // serialises in-memory config production (mutators + reload)

	// metaMu guards the store metadata that a reload republishes
	// (resolver, knownProviders, overrides, loadedPaths,
	// rawProjectDirectory). It is deliberately separate from writeMu:
	// writeMu is held for the whole reload, which can take seconds while
	// providers are discovered, and readers like Resolver() must not wait
	// on it.
	metaMu sync.RWMutex

	// rawProjectDirectory is options.project_directory as written in the
	// merged config files, before defaulting. A reload keeps the existing
	// directory, so comparing raw values is the only way to tell that the
	// configured one changed. Guarded by metaMu.
	rawProjectDirectory string

	// agentDefaults are the agent .md defaults from the latest successful
	// plugin discovery. Reloads rebuild Agents from them before publishing,
	// so a published Config never loses its plugin agents. Guarded by
	// writeMu.
	agentDefaults map[string]Agent

	// bouncerValidator checks the effective bouncer thresholds (with the
	// consumer's defaults merged in) before a reload publishes. Guarded by
	// writeMu.
	bouncerValidator func(*Bouncer) error
	// credentialObserver hears each provider credential set in this
	// process (a login, a refreshed token, a new key), so secret masking
	// learns it before any model prints it.
	credentialObserver atomic.Pointer[func(ProviderConfig)]

	// startupConfig, startupBouncer, and startupRawProjectDir are captured
	// once at the end of Load. They are the baseline for RestartRequired,
	// so a pending restart stays reported across reloads. They represent
	// what this process has applied, so the in-app toggles that apply a
	// change live (compact mode, transparency, Docker MCP) update
	// startupConfig too; nothing else changes them. Guarded by metaMu.
	startupConfig        *Config
	startupBouncer       *TrustedBouncer
	startupRawProjectDir string

	// insideWorktree records whether the working directory was inside a git
	// worktree at Load, so reloads apply the same environment defaults
	// without running git again.
	insideWorktree bool

	// refreshSF collapses concurrent in-process OAuth refreshes for the
	// same provider into a single attempt. Combined with the per-provider
	// cross-process refresh lock, it ensures only one token exchange runs
	// at a time. See RefreshOAuthToken.
	refreshSF singleflight.Group

	// exchangeToken performs the provider-specific OAuth token exchange.
	// It is a field so tests can substitute a fake exchange without making
	// real network calls. Production code leaves it nil, and exchange falls
	// back to the real provider clients.
	exchangeToken func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error)

	// authSignalMu guards authSignals, which maps provider IDs to
	// channels that WaitForTokenChange blocks on. SignalAuthComplete
	// closes the channel to unblock waiters; a new channel is created
	// on the next wait.
	authSignalMu sync.Mutex
	authSignals  map[string]chan struct{}
}

// SetAgentDefaults records the agent .md defaults from the latest
// successful plugin discovery and publishes a Config whose Agents are
// rebuilt from them. Later reloads reuse them, so a failed rediscovery
// never strips plugin agents.
func (s *ConfigStore) SetAgentDefaults(defaults map[string]Agent) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.agentDefaults = maps.Clone(defaults)
	// The shallow clone carries userAgentOverrides and agentsInitialized,
	// so user overrides from config still apply on top of the defaults.
	nc := s.Config().cloneForWrite()
	nc.Agents = nc.SetupAgentsWithDefaults(s.agentDefaults)
	s.setConfig(nc)
}

// SetBouncerValidator registers a check that a reload runs on the reloaded
// bouncer block before publishing. Its error fails the reload and leaves
// the previous config live. It exists because config validation leaves
// unset thresholds unchecked, so a value can be valid on its own and only
// conflict once the consumer's defaults are merged in.
func (s *ConfigStore) SetBouncerValidator(fn func(*Bouncer) error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.bouncerValidator = fn
}

// StartupSnapshot returns the config, trusted bouncer, and raw
// options.project_directory captured at the end of Load, updated only by
// the in-app toggles that apply their change live.
func (s *ConfigStore) StartupSnapshot() (*Config, *TrustedBouncer, string) {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.startupConfig, s.startupBouncer, s.startupRawProjectDir
}

// DiagramsEnabled reports whether Mermaid fences render as diagrams, as
// configured at startup, and never in a headless run. Turning it on or off needs a restart, so the UI
// and the system prompt read this rather than the live config and never
// disagree.
func (s *ConfigStore) DiagramsEnabled() bool {
	cfg, _, _ := s.StartupSnapshot()
	if cfg == nil {
		cfg = s.Config()
	}
	if s.Overrides().Headless {
		return false
	}
	return cfg.Options == nil || cfg.Options.TUI.DiagramsEnabled()
}

// DiagramFixEnabled reports whether a reply's diagrams that don't render
// get a fix turn, as configured at startup. It needs DiagramsEnabled.
func (s *ConfigStore) DiagramFixEnabled() bool {
	if !s.DiagramsEnabled() {
		return false
	}
	cfg, _, _ := s.StartupSnapshot()
	if cfg == nil {
		cfg = s.Config()
	}
	return cfg.Options == nil || cfg.Options.TUI.DiagramFixEnabled()
}

// markAppliedLive records a change this process has already applied in the
// startup snapshot, so RestartRequired doesn't report it.
func (s *ConfigStore) markAppliedLive(apply func(*Config)) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if s.startupConfig == nil {
		return
	}
	nc := s.startupConfig.cloneForWrite()
	apply(nc)
	s.startupConfig = nc
}

// RawProjectDirectory returns options.project_directory as written in the
// config files at the latest load or reload, before defaulting.
func (s *ConfigStore) RawProjectDirectory() string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.rawProjectDirectory
}

// captureStartupSnapshot records the RestartRequired baseline. Load calls
// it once, on every successful return path.
func (s *ConfigStore) captureStartupSnapshot() {
	cfg, tb, raw := s.Config(), s.TrustedBouncer(), s.RawProjectDirectory()
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	s.startupConfig = cfg
	s.startupBouncer = tb
	s.startupRawProjectDir = raw
}

// Config returns the pure-data config struct (read-only after load).
//
// The pointer read is guarded by configMu so it can never tear against
// the reload swap in reloadFromDiskLocked. Reloads build a brand-new
// Config and swap it in rather than mutating the live one, so holding the
// returned pointer stays safe even across a concurrent reload — the reader
// keeps reading its (now immutable) snapshot.
func (s *ConfigStore) Config() *Config {
	s.configMu.RLock()
	defer s.configMu.RUnlock()
	return s.config
}

// setConfig atomically swaps the active config pointer under configMu.
// Used by the reload path; in-place field mutators leave the pointer
// untouched and run under mu instead.
func (s *ConfigStore) setConfig(cfg *Config) {
	s.configMu.Lock()
	s.config = cfg
	s.configMu.Unlock()
	if fn := s.onChange.Load(); fn != nil {
		(*fn)()
	}
}

// OnChange sets fn to hear every change to the active config, whoever
// made it; nil stops it. fn runs on the changing goroutine, often under
// the store's write lock, so it must only signal.
func (s *ConfigStore) OnChange(fn func()) {
	if fn == nil {
		s.onChange.Store(nil)
		return
	}
	s.onChange.Store(&fn)
}

// setMeta republishes the store metadata that a reload rebuilds. It is
// guarded by metaMu rather than writeMu so readers (Resolver, LoadedPaths,
// ...) can run while a reload holds writeMu.
func (s *ConfigStore) setMeta(
	loadedPaths []string,
	resolver VariableResolver,
	providers []catwalk.Provider,
	overrides RuntimeOverrides,
	workspacePath string,
	rawProjectDirectory string,
) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	s.loadedPaths = loadedPaths
	s.resolver = resolver
	s.knownProviders = providers
	s.overrides = overrides
	s.workspacePath = workspacePath
	s.rawProjectDirectory = rawProjectDirectory
}

// WorkingDir returns the current working directory.
func (s *ConfigStore) WorkingDir() string {
	return s.workingDir
}

// Resolver returns the variable resolver.
func (s *ConfigStore) Resolver() VariableResolver {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.resolver
}

// Resolve resolves a variable reference using the configured resolver.
func (s *ConfigStore) Resolve(key string) (string, error) {
	s.metaMu.RLock()
	r := s.resolver
	s.metaMu.RUnlock()
	if r == nil {
		return "", fmt.Errorf("no variable resolver configured")
	}
	return r.ResolveValue(key)
}

// KnownProviders returns the list of known providers.
func (s *ConfigStore) KnownProviders() []catwalk.Provider {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.knownProviders
}

// SetupAgents configures the default agent roster and applies any user
// overrides and disabled-agent removals from the config.
func (s *ConfigStore) SetupAgents() {
	s.Config().SetupAgents()
}

// Overrides returns the runtime overrides for this store.
//
// metaMu only guards the read of the field itself; the returned pointer
// escapes the lock, and callers (e.g. YoloLevel setup at startup) write
// through it unsynchronised. That is tolerable for YoloLevel because it is
// written during single-threaded startup and read-only afterwards — do not
// write through this pointer once the app is serving. Models is different:
// it is mutated at runtime by pinPreferredModelLocked under writeMu and must
// only be touched through methods that hold writeMu, never via this pointer.
func (s *ConfigStore) Overrides() *RuntimeOverrides {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return &s.overrides
}

// ChiefSessionID returns the chief session override, read under the lock
// a reload writes overrides under, for readers on other goroutines.
func (s *ConfigStore) ChiefSessionID() string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.overrides.ChiefSessionID
}

// LoadedPaths returns the config file paths that were successfully loaded.
func (s *ConfigStore) LoadedPaths() []string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return slices.Clone(s.loadedPaths)
}

// configPath returns the file path for the given scope.
func (s *ConfigStore) configPath(scope Scope) (string, error) {
	switch scope {
	case ScopeWorkspace:
		if s.workspacePath == "" {
			return "", ErrNoWorkspaceConfig
		}
		return s.workspacePath, nil
	default:
		return s.globalDataPath, nil
	}
}

// atomicWrite reads the config file for the given scope, hands the raw bytes
// to fn, and writes the result back atomically. The in-process mu serialises
// the read-modify-write so two goroutines cannot clobber each other's edits.
//
// Unlike upstream, this takes no cross-process file lock: the flock helper
// lives in a package we have not adopted. Concurrent writes from separate
// Anvil processes can still lose an update, though the atomic rename means a
// reader never observes a torn file.
func (s *ConfigStore) atomicWrite(scope Scope, fn func(current []byte) ([]byte, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, err := s.configPath(scope)
	if err != nil {
		return err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			data = []byte("{}")
		} else {
			return fmt.Errorf("read config file: %w", err)
		}
	}

	newData, err := fn(data)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("failed to create config directory %q: %w", path, err)
	}

	return AtomicWriteFile(path, newData, 0o600)
}

// HasConfigField checks whether a key exists in the config file for the given
// scope.
func (s *ConfigStore) HasConfigField(scope Scope, key string) bool {
	path, err := s.configPath(scope)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return gjson.Get(string(data), key).Exists()
}

// SetConfigField sets a key/value pair in the config file for the given scope.
// After a successful write, it automatically reloads config to keep in-memory
// state fresh.
func (s *ConfigStore) SetConfigField(scope Scope, key string, value any) error {
	return s.SetConfigFields(scope, map[string]any{key: value})
}

// SetConfigFields sets multiple key/value pairs in the config file for the
// given scope in a single write, then reloads in-memory state from disk.
//
// Use this for arbitrary external edits where the in-memory effect of the
// change is not known ahead of time. The typed mutators (which know exactly
// what changed) go through update instead and skip the reload.
//
// The write is protected by an in-process mutex and a cross-process flock
// to prevent races between concurrent writers in different processes.
func (s *ConfigStore) SetConfigFields(scope Scope, kv map[string]any) error {
	if err := s.writeConfigFields(scope, kv); err != nil {
		return err
	}
	// Auto-reload to keep in-memory state fresh after config edits.
	// We use context.Background() since this is an internal operation that
	// shouldn't be cancelled by user context.
	if err := s.autoReload(context.Background()); err != nil {
		// Log warning but don't fail the write - disk is already updated.
		slog.Warn("Config file updated but failed to reload in-memory state", "error", err)
	}
	return nil
}

// writeConfigFields persists key/value pairs to the config file. It does not
// touch in-memory config state or the staleness snapshot: callers either
// reload (SetConfigFields, whose reload recaptures the snapshot) or have
// already published an updated clone and capture the snapshot themselves
// (update). Both of those run under writeMu, which is what keeps the
// snapshot map free of concurrent writers.
func (s *ConfigStore) writeConfigFields(scope Scope, kv map[string]any) error {
	// Sort keys for deterministic output regardless of map iteration
	// order. This also ensures consistent results when callers pass
	// overlapping JSONPath keys (e.g. "a" and "a.b").
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	return s.atomicWrite(scope, func(data []byte) ([]byte, error) {
		v := string(data)
		for _, key := range keys {
			var sErr error
			if v, sErr = sjson.Set(v, key, kv[key]); sErr != nil {
				return nil, fmt.Errorf("failed to set config field %s: %w", key, sErr)
			}
		}
		return []byte(v), nil
	})
}

// mutateInMemory applies a copy-on-write change to the config without
// persisting. Under writeMu it clones the live config, lets mutate edit the
// clone, and publishes it. This is the single primitive every in-memory
// config change goes through, so a published Config is never mutated in
// place and readers always see a consistent snapshot.
func (s *ConfigStore) mutateInMemory(mutate func(*Config)) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	nc := s.Config().cloneForWrite()
	mutate(nc)
	s.setConfig(nc)
}

// update applies a copy-on-write change and persists the reported fields.
// mutate edits the clone and returns the JSON-path fields to write to disk;
// because the clone already reflects the change, no reload is needed.
// Returning an empty map publishes the clone without a disk write.
func (s *ConfigStore) update(scope Scope, mutate func(*Config) map[string]any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.updateLocked(scope, mutate)
}

// updateLocked is the lock-free core of update. Caller must hold writeMu.
func (s *ConfigStore) updateLocked(scope Scope, mutate func(*Config) map[string]any) error {
	nc := s.Config().cloneForWrite()
	fields := mutate(nc)
	s.setConfig(nc)
	if len(fields) == 0 {
		return nil
	}
	if err := s.writeConfigFields(scope, fields); err != nil {
		return err
	}
	// Refresh the staleness snapshot so the file watcher does not treat
	// our own write as an external change. Safe to touch the snapshot map
	// here because we hold writeMu.
	if path, err := s.configPath(scope); err == nil {
		s.captureStalenessSnapshot(append(slices.Clone(s.loadedPaths), path))
	}
	return nil
}

// OverridePreferredModel sets the preferred model for the given type in
// memory only, without persisting. It is for per-run overrides (such as the
// non-interactive --model flags) that must not be written to the user's
// config file.
func (s *ConfigStore) OverridePreferredModel(modelType SelectedModelType, model SelectedModel) {
	s.mutateInMemory(func(c *Config) {
		if c.Models == nil {
			c.Models = make(map[SelectedModelType]SelectedModel)
		}
		c.Models[modelType] = model
		s.pinPreferredModelLocked(modelType, model)
	})
}

// RestorePinnedModels pins the model choices a restarted instance made
// before its restart, in memory only, as OverridePreferredModel does. A
// model the provider catalogs no longer list is left to the config files.
func (s *ConfigStore) RestorePinnedModels(models map[SelectedModelType]SelectedModel) {
	for _, modelType := range slices.Sorted(maps.Keys(models)) {
		model := models[modelType]
		if s.Config().GetModel(model.Provider, model.Model) == nil {
			slog.Warn("Not restoring a model chosen before the restart: it's no longer available", "type", modelType, "provider", model.Provider, "model", model.Model)
			continue
		}
		s.OverridePreferredModel(modelType, model)
	}
}

// PinnedModels returns a copy of the model choices made in this instance.
func (s *ConfigStore) PinnedModels() map[SelectedModelType]SelectedModel {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return maps.Clone(s.overrides.Models)
}

// pinPreferredModelLocked records a model choice made in this instance so
// that a later config reload cannot replace it with a choice made
// somewhere else. Several Anvil instances share one global config file, so
// a reload triggered by an unrelated write (a token refresh, say) would
// otherwise import whichever model a sibling instance last selected and
// switch models out from under the user mid-session.
//
// Caller must hold writeMu.
func (s *ConfigStore) pinPreferredModelLocked(modelType SelectedModelType, model SelectedModel) {
	if s.overrides.Models == nil {
		s.overrides.Models = make(map[SelectedModelType]SelectedModel)
	}
	s.overrides.Models[modelType] = model
}

// RemoveConfigField removes a key from the config file for the given scope.
// After a successful write, it automatically reloads config to keep in-memory
// state fresh.
//
// The read-modify-write goes through atomicWrite so it is serialised (via
// mu) against concurrent writers like SetConfigFields, and readers never
// observe a torn file. Removing a key from a missing file is a no-op write
// of the empty object rather than an error, making removal idempotent.
func (s *ConfigStore) RemoveConfigField(scope Scope, key string) error {
	if err := s.atomicWrite(scope, func(data []byte) ([]byte, error) {
		newValue, err := sjson.Delete(string(data), key)
		if err != nil {
			return nil, fmt.Errorf("failed to delete config field %s: %w", key, err)
		}
		return []byte(newValue), nil
	}); err != nil {
		return err
	}

	// Auto-reload to keep in-memory state fresh after config edits.
	if err := s.autoReload(context.Background()); err != nil {
		slog.Warn("Config file updated but failed to reload in-memory state", "error", err)
	}

	return nil
}

// UpdatePreferredModel updates the preferred model for the given type and
// persists it to the config file at the given scope. The selected model and
// the recent-models list are written together in a single config write.
//
// The write skips the full disk reparse/reload (which would rebuild the
// provider catalog and agents on every model switch and dominate selection
// latency); agents are refreshed separately by the caller (see
// UpdateAgentModel).
func (s *ConfigStore) UpdatePreferredModel(scope Scope, modelType SelectedModelType, model SelectedModel) error {
	return s.update(scope, func(c *Config) map[string]any {
		return s.updatePreferredModelFields(c, modelType, model)
	})
}

// updatePreferredModelFields builds the fields map for persisting a preferred
// model change. Shared between UpdatePreferredModel and direct updateLocked
// callers (e.g. Load). Caller must hold writeMu.
func (s *ConfigStore) updatePreferredModelFields(c *Config, modelType SelectedModelType, model SelectedModel) map[string]any {
	if c.Models == nil {
		c.Models = make(map[SelectedModelType]SelectedModel)
	}
	c.Models[modelType] = model
	s.pinPreferredModelLocked(modelType, model)

	fields := map[string]any{
		fmt.Sprintf("models.%s", modelType): model,
	}
	if updated, changed := nextRecentModels(c, modelType, model); changed {
		if c.RecentModels == nil {
			c.RecentModels = make(map[SelectedModelType][]SelectedModel)
		}
		c.RecentModels[modelType] = updated
		fields[fmt.Sprintf("recent_models.%s", modelType)] = updated
	}
	return fields
}

// LastPermissionTriage returns when permission triage last ran, or the
// zero time if it never has.
func (s *ConfigStore) LastPermissionTriage() time.Time {
	sec := s.Config().LastPermissionTriage
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

// SetLastPermissionTriage records when permission triage last ran in the
// global data file.
func (s *ConfigStore) SetLastPermissionTriage(t time.Time) error {
	return s.update(ScopeGlobal, func(c *Config) map[string]any {
		c.LastPermissionTriage = t.Unix()
		return map[string]any{"last_permission_triage": c.LastPermissionTriage}
	})
}

// SetExpandActions sets whether turns start with their actions expanded
// and persists it. A chat reads it whenever it loads a session, so it
// never asks for a restart and is recorded as applied.
func (s *ConfigStore) SetExpandActions(scope Scope, enabled bool) error {
	if err := s.update(scope, func(c *Config) map[string]any {
		c.ensureTUI().ExpandActions = enabled
		return map[string]any{"options.tui.expand_actions": enabled}
	}); err != nil {
		return err
	}
	s.markAppliedLive(func(c *Config) { c.ensureTUI().ExpandActions = enabled })
	return nil
}

// SetCompactMode sets the compact mode setting and persists it.
// The UI applies the change live, so it is recorded as applied.
func (s *ConfigStore) SetCompactMode(scope Scope, enabled bool) error {
	if err := s.update(scope, func(c *Config) map[string]any {
		c.ensureTUI().CompactMode = enabled
		return map[string]any{"options.tui.compact_mode": enabled}
	}); err != nil {
		return err
	}
	s.markAppliedLive(func(c *Config) { c.ensureTUI().CompactMode = enabled })
	return nil
}

// SetTransparentBackground sets the transparent background setting and persists it.
// The UI applies the change live, so it is recorded as applied.
func (s *ConfigStore) SetTransparentBackground(scope Scope, enabled bool) error {
	if err := s.update(scope, func(c *Config) map[string]any {
		c.ensureTUI().Transparent = &enabled
		return map[string]any{"options.tui.transparent": enabled}
	}); err != nil {
		return err
	}
	s.markAppliedLive(func(c *Config) {
		v := enabled
		c.ensureTUI().Transparent = &v
	})
	return nil
}

// SetProviderAPIKey sets the API key for a provider and persists it.
//
// OpenAI and xAI hold exactly one credential: storing a ChatGPT or Grok
// login removes a previously entered API key, and storing an API key
// removes a previous login and its model catalog.
func (s *ConfigStore) SetProviderAPIKey(scope Scope, providerID string, apiKey any) error {
	var cred providerCredential
	switch v := apiKey.(type) {
	case string:
		cred = apiKeyCredential(v)
	case *oauth.Token:
		cred = loginCredential{v}
	default:
		return fmt.Errorf("unsupported credential type %T for provider %s", apiKey, providerID)
	}
	if err := cred.save(s, scope, providerID); err != nil {
		return err
	}
	// A subscription login also fetches the model catalog it grants, so
	// the models dialog can offer it straight away. Deferred so the fetch
	// sees the login in memory.
	if _, isLogin := cred.(loginCredential); isLogin && HasSubscriptionLogin(providerID) {
		defer s.refetchSubscriptionModels(context.Background(), scope, providerID)
	}

	cfg := s.Config()
	providerConfig, exists := cfg.Providers.Get(providerID)
	if !exists {
		// KnownProviders takes metaMu; a bare s.knownProviders read here
		// would race the setMeta republish during a concurrent reload.
		known := s.KnownProviders()
		idx := slices.IndexFunc(known, func(p catwalk.Provider) bool { return string(p.ID) == providerID })
		if idx < 0 {
			return fmt.Errorf("provider with ID %s not found in known providers", providerID)
		}
		p := known[idx]
		providerConfig = ProviderConfig{
			ID:           providerID,
			Name:         p.Name,
			BaseURL:      p.APIEndpoint,
			Type:         p.Type,
			ExtraHeaders: make(map[string]string),
			ExtraParams:  make(map[string]string),
			Models:       p.Models,
		}
	}
	cred.apply(&providerConfig, providerID)
	cfg.Providers.Set(providerID, providerConfig)
	s.observeCredential(providerConfig)
	return nil
}

// observeCredential tells the credential observer about a provider whose
// credential was just set.
func (s *ConfigStore) observeCredential(pc ProviderConfig) {
	if observe := s.credentialObserver.Load(); observe != nil {
		(*observe)(pc)
	}
}

// providerCredential is a credential the user gave a provider. It owns
// both halves of storing it: what goes to disk, and how the in-memory
// provider config changes.
type providerCredential interface {
	// save persists the credential, removing whichever other credential
	// it replaces.
	save(s *ConfigStore, scope Scope, providerID string) error
	// apply updates the in-memory provider config to match what save
	// wrote.
	apply(pc *ProviderConfig, providerID string)
}

// apiKeyCredential is an API key. For a provider with a subscription
// login it retires that login and the model catalog it granted.
type apiKeyCredential string

func (k apiKeyCredential) save(s *ConfigStore, scope Scope, providerID string) error {
	if err := s.SetConfigField(scope, fmt.Sprintf("providers.%s.api_key", providerID), string(k)); err != nil {
		return fmt.Errorf("failed to save api key to config file: %w", err)
	}
	if !HasSubscriptionLogin(providerID) {
		return nil
	}
	for _, field := range []string{"oauth", subscriptionCatalogField(providerID)} {
		if err := s.RemoveConfigField(scope, fmt.Sprintf("providers.%s.%s", providerID, field)); err != nil {
			return err
		}
	}
	return nil
}

func (k apiKeyCredential) apply(pc *ProviderConfig, providerID string) {
	pc.APIKey = string(k)
	if HasSubscriptionLogin(providerID) {
		pc.OAuthToken = nil
		pc.ChatGPTModels = nil
		pc.GrokModels = nil
	}
}

// loginCredential is an OAuth login. An OpenAI (ChatGPT) login retires
// the API key.
type loginCredential struct{ token *oauth.Token }

func (l loginCredential) save(s *ConfigStore, scope Scope, providerID string) error {
	// Hold the refresh lock across the write so a peer's in-flight token
	// exchange cannot land on top of a credential the user just obtained
	// interactively — which would silently invalidate the login they only
	// just completed.
	write := func() error {
		return s.SetConfigFields(scope, tokenFields(providerID, l.token))
	}
	if err := s.withRefreshLock(providerID, write); err != nil {
		return err
	}
	if providerID != string(catwalk.InferenceProviderOpenAI) {
		return nil
	}
	return s.RemoveConfigField(scope, fmt.Sprintf("providers.%s.api_key", providerID))
}

func (l loginCredential) apply(pc *ProviderConfig, providerID string) {
	pc.OAuthToken = l.token
	if providerID == string(catwalk.InferenceProviderOpenAI) {
		pc.APIKey = ""
		return
	}
	pc.APIKey = l.token.AccessToken
	if providerID == string(catwalk.InferenceProviderAnthropic) {
		pc.SetupAnthropic()
	}
}

// RefreshOAuthToken refreshes the OAuth token for the given provider
// unconditionally. After a 401, use RefreshRejectedOAuthToken instead.
//
// Some OAuth providers rotate refresh tokens: each exchange consumes the
// caller's refresh token, issues a new pair, and revokes the old one. If
// two Anvil instances (or two goroutines) refresh concurrently with the
// same stored refresh token, the second exchange reuses an already-revoked
// token, trips the provider's reuse detection, and revokes the entire
// token family — leaving both with dead tokens even though each refresh
// "succeeded".
//
// To prevent that, refreshes are single-flighted at two levels:
//
//   - In-process: refreshSF collapses concurrent goroutines for the same
//     provider into one attempt.
//   - Cross-process: a per-provider advisory lock is held across the whole
//     read-decide-exchange-write cycle, so only one process exchanges at a
//     time. A process that acquires the lock after a peer rotated finds the
//     peer's fresh token on disk and adopts it instead of exchanging.
func (s *ConfigStore) RefreshOAuthToken(ctx context.Context, scope Scope, providerID string) error {
	key := fmt.Sprintf("%d\x00%s", scope, providerID)
	_, err, _ := s.refreshSF.Do(key, func() (any, error) {
		return nil, s.refreshOAuthTokenLocked(ctx, scope, providerID)
	})
	return err
}

// RefreshRejectedOAuthToken refreshes the provider's OAuth token after the
// provider rejected rejected, the access token a request was sent with. It
// exchanges only while rejected is still the live token. Every exchange
// revokes the access token before it, so when another session has already
// replaced the rejected token, exchanging again would revoke the token
// that session is now using, and its next request would fail and exchange
// in turn. When the token has moved on, the caller only needs to rebuild
// its models from the live config.
func (s *ConfigStore) RefreshRejectedOAuthToken(ctx context.Context, scope Scope, providerID, rejected string) error {
	if s.oauthTokenReplaced(providerID, rejected) {
		return nil
	}
	key := fmt.Sprintf("%d\x00%s", scope, providerID)
	_, err, _ := s.refreshSF.Do(key, func() (any, error) {
		// A flight that ended between the check above and this one may
		// already have replaced it.
		if s.oauthTokenReplaced(providerID, rejected) {
			return nil, nil
		}
		return nil, s.refreshOAuthTokenLocked(ctx, scope, providerID)
	})
	return err
}

// oauthTokenReplaced reports whether the provider's live OAuth access token
// is no longer rejected.
func (s *ConfigStore) oauthTokenReplaced(providerID, rejected string) bool {
	pc, ok := s.Config().Providers.Get(providerID)
	if !ok || pc.OAuthToken == nil {
		return false
	}
	return pc.OAuthToken.AccessToken != rejected
}

// refreshOAuthTokenLocked performs the cross-process single-flighted
// refresh. It is invoked through refreshSF, so at most one goroutine per
// provider runs it at a time within this process.
func (s *ConfigStore) refreshOAuthTokenLocked(ctx context.Context, scope Scope, providerID string) error {
	cfg := s.Config()
	providerConfig, exists := cfg.Providers.Get(providerID)
	if !exists {
		return fmt.Errorf("provider %s not found", providerID)
	}
	if providerConfig.OAuthToken == nil {
		return fmt.Errorf("provider %s does not have an OAuth token", providerID)
	}
	entryToken := providerConfig.OAuthToken

	// Acquire the per-provider cross-process refresh lock. This is a
	// dedicated lock file, not the config-write lock, and it does not take
	// s.mu — so the network exchange below cannot stall unrelated config
	// operations. The deadline exceeds the exchange timeout so that a peer
	// mid-exchange has time to publish a token we can adopt. Lock ordering:
	// the refresh lock is always taken before the config-write lock (via
	// SetConfigFields), never the reverse, so no deadlock is possible.
	lockCtx, cancel := context.WithTimeout(ctx, refreshLockDeadline)
	defer cancel()
	release, lockErr := lock.File(lockCtx, s.refreshLockPath(providerID))
	if lockErr != nil {
		// Could not acquire the lock (peer wedged or deadline hit). Prefer a
		// usable token already on disk over forcing our own exchange, which
		// would risk reusing a rotated refresh token.
		if diskToken := s.usableDiskToken(scope, providerID, entryToken); diskToken != nil {
			slog.Warn("Refresh lock unavailable; adopting token from disk", "provider", providerID, "error", lockErr)
			return s.applyToken(providerConfig, diskToken, providerID)
		}
		return fmt.Errorf("acquire refresh lock for provider %s: %w", providerID, lockErr)
	}
	defer release()

	// Now that we hold the lock, disk is the authority on which credential
	// is current: a peer may have rotated ours away while we waited. Adopt
	// a newer token outright when it is still usable, and otherwise switch
	// to its refresh token for the exchange below. Presenting our own
	// already-rotated refresh token would trip the provider's reuse
	// detection and revoke the whole family, forcing an interactive login.
	if diskToken := s.newerDiskToken(scope, providerID, entryToken); diskToken != nil {
		if !diskToken.IsExpired() {
			slog.Info("Adopting token refreshed by another session", "provider", providerID)
			return s.applyToken(providerConfig, diskToken, providerID)
		}
		slog.Info("Exchanging with refresh token rotated by another session", "provider", providerID)
		entryToken = diskToken
	}

	// Disk still holds our token (or no newer peer token exists) and we hold
	// the lock, so we are the sole exchanger. Perform the exchange.
	refreshedToken, refreshErr := s.exchange(ctx, providerID, entryToken)
	if refreshErr != nil {
		// The exchange may have failed because a peer rotated the refresh
		// token in a window we did not cover. Re-check disk: adopt a usable
		// token, or retry once with the peer's newer refresh token.
		if diskToken := s.newerDiskToken(scope, providerID, entryToken); diskToken != nil {
			if !diskToken.IsExpired() {
				slog.Info("Adopting token refreshed by another session after exchange failure", "provider", providerID)
				return s.applyToken(providerConfig, diskToken, providerID)
			}
			slog.Info("Retrying exchange with refresh token rotated by another session", "provider", providerID)
			refreshedToken, refreshErr = s.exchange(ctx, providerID, diskToken)
		}
	}
	if refreshErr != nil {
		return fmt.Errorf("failed to refresh OAuth token for provider %s: %w", providerID, refreshErr)
	}

	slog.Info("Successfully refreshed OAuth token", "provider", providerID)
	if err := s.applyToken(providerConfig, refreshedToken, providerID); err != nil {
		return err
	}

	if err := s.SetConfigFields(scope, tokenFields(providerID, refreshedToken)); err != nil {
		return fmt.Errorf("failed to persist refreshed token: %w", err)
	}
	return nil
}

// tokenFields builds the config fields that persist an OAuth token. The
// OpenAI provider does not mirror the access token into api_key: the
// coordinator sends ChatGPT logins to the Codex backend with the token
// itself, and an api_key there would read as a separate credential.
func tokenFields(providerID string, token *oauth.Token) map[string]any {
	fields := map[string]any{
		fmt.Sprintf("providers.%s.oauth", providerID): token,
	}
	if providerID != string(catwalk.InferenceProviderOpenAI) {
		fields[fmt.Sprintf("providers.%s.api_key", providerID)] = token.AccessToken
	}
	return fields
}

// subscriptionCatalogField is the config key, under the provider, holding
// the model catalog a subscription login grants.
func subscriptionCatalogField(providerID string) string {
	if providerID == string(catwalk.InferenceProviderXAI) {
		return "grok_models"
	}
	return "chatgpt_models"
}

// fetchSubscriptionModels fetches the model catalog a subscription login
// grants. A package variable so tests can stub the network call.
var fetchSubscriptionModels = func(ctx context.Context, providerID string, token *oauth.Token) ([]catwalk.Model, error) {
	if providerID == string(catwalk.InferenceProviderXAI) {
		return grok.Models(ctx, token)
	}
	return openai.Models(ctx, token)
}

// refetchSubscriptionModels stores the model catalog the provider's
// ChatGPT or Grok login grants. Best effort: a failure leaves the
// existing catalog in place and the login still succeeds.
func (s *ConfigStore) refetchSubscriptionModels(ctx context.Context, scope Scope, providerID string) {
	pc, ok := s.Config().Providers.Get(providerID)
	if !ok || pc.OAuthToken == nil {
		return
	}
	// The models endpoint rejects a stale token with a 401, so renew an
	// expired one first. A failed refresh falls through to the old token,
	// which keeps the existing catalog in place.
	if pc.OAuthToken.IsExpired() {
		if err := s.RefreshOAuthToken(ctx, scope, providerID); err != nil {
			slog.Warn("Failed to refresh the subscription token before fetching its model catalog", "provider", providerID, "error", err)
		}
		if refreshed, ok := s.Config().Providers.Get(providerID); ok && refreshed.OAuthToken != nil {
			pc = refreshed
		}
	}
	models, err := fetchSubscriptionModels(ctx, providerID, pc.OAuthToken)
	if err != nil {
		slog.Warn("Failed to fetch the subscription model catalog", "provider", providerID, "error", err)
		return
	}
	field := subscriptionCatalogField(providerID)
	store := func(c *Config) map[string]any {
		p, ok := c.Providers.Get(providerID)
		if !ok {
			return nil
		}
		if providerID == string(catwalk.InferenceProviderXAI) {
			p.GrokModels = models
		} else {
			p.ChatGPTModels = models
		}
		c.Providers.Set(providerID, p)
		return map[string]any{fmt.Sprintf("providers.%s.%s", providerID, field): models}
	}
	if err := s.update(scope, store); err != nil {
		slog.Warn("Failed to persist the subscription model catalog", "provider", providerID, "error", err)
	}
}

// RefreshSubscriptionModels re-fetches the ChatGPT and Grok catalogs of
// signed-in providers. Those catalogs are otherwise only fetched at login
// and would go stale as the plans change; run it in the background once
// per start. Best effort, like refetchSubscriptionModels.
func (s *ConfigStore) RefreshSubscriptionModels(ctx context.Context) {
	for _, providerID := range []string{string(catwalk.InferenceProviderOpenAI), string(catwalk.InferenceProviderXAI)} {
		s.refetchSubscriptionModels(ctx, ScopeGlobal, providerID)
	}
}

// RefetchMissingSubscriptionModels fills in the ChatGPT or Grok catalog
// when a provider is signed in but has none, because the fetch at login
// failed or the credentials predate it. A no-op once a catalog exists, so
// callers can run it on every model update.
func (s *ConfigStore) RefetchMissingSubscriptionModels(ctx context.Context) {
	for _, providerID := range []string{string(catwalk.InferenceProviderOpenAI), string(catwalk.InferenceProviderXAI)} {
		if pc, _ := s.Config().Providers.Get(providerID); len(pc.SubscriptionModels()) > 0 {
			continue
		}
		s.refetchSubscriptionModels(ctx, ScopeGlobal, providerID)
	}
}

// WaitForTokenChange blocks until SignalAuthComplete is called for the
// given provider or the context is cancelled. It is used by OnAuthRefresh
// callbacks to wait for interactive re-authentication to complete before
// retrying a failed request. The channel is created atomically with the
// wait registration so a concurrent SignalAuthComplete cannot miss it.
func (s *ConfigStore) WaitForTokenChange(ctx context.Context, providerID string) error {
	s.authSignalMu.Lock()
	ch, ok := s.authSignals[providerID]
	if !ok {
		ch = make(chan struct{})
		if s.authSignals == nil {
			s.authSignals = make(map[string]chan struct{})
		}
		s.authSignals[providerID] = ch
	}
	s.authSignalMu.Unlock()

	select {
	case <-ch:
		// Remove the consumed signal so a subsequent
		// SignalAuthComplete does not close an already-closed
		// channel.
		s.authSignalMu.Lock()
		if s.authSignals[providerID] == ch {
			delete(s.authSignals, providerID)
		}
		s.authSignalMu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SignalAuthComplete unblocks any goroutine waiting in WaitForTokenChange
// for the given provider. If no waiter exists yet, it pre-creates and
// immediately closes the channel so a subsequent WaitForTokenChange
// returns without blocking. This eliminates the race where the signal
// fires before the waiter registers.
func (s *ConfigStore) SignalAuthComplete(providerID string) {
	s.authSignalMu.Lock()
	defer s.authSignalMu.Unlock()
	if ch, ok := s.authSignals[providerID]; ok {
		delete(s.authSignals, providerID)
		select {
		case <-ch:
			// Already closed by a previous signal; nothing to do.
		default:
			close(ch)
		}
	} else {
		// No waiter yet. Pre-create a closed channel so the next
		// WaitForTokenChange returns immediately.
		if s.authSignals == nil {
			s.authSignals = make(map[string]chan struct{})
		}
		ch := make(chan struct{})
		close(ch)
		s.authSignals[providerID] = ch
	}
}

// newerDiskToken returns the on-disk token for the provider when it is
// newer than entryToken — i.e. another session (possibly in another
// process) has already rotated the credential. It returns nil when disk
// holds nothing newer than what we started with.
//
// Newness is judged by expiry as well as identity, so a config file that
// somehow holds an older token cannot drag us backwards. The result may
// itself be expired: providers that rotate refresh tokens invalidate ours
// the moment a peer refreshes, so the peer's refresh token is the only one
// the provider will still accept even after its access token ages out.
// Callers decide whether to adopt the token wholesale or merely borrow its
// refresh token.
func (s *ConfigStore) newerDiskToken(scope Scope, providerID string, entryToken *oauth.Token) *oauth.Token {
	diskToken, err := s.loadTokenFromDisk(scope, providerID)
	if err != nil {
		slog.Warn("Failed to read token from config file", "provider", providerID, "error", err)
		return nil
	}
	if diskToken == nil {
		return nil
	}
	if diskToken.AccessToken == entryToken.AccessToken {
		// Same token we started with; nobody rotated since.
		return nil
	}
	if diskToken.RefreshToken == "" && entryToken.RefreshToken != "" {
		// Adopting would strand us with no way to refresh later, and
		// there is nothing to borrow for an exchange.
		return nil
	}
	if diskToken.ExpiresAt < entryToken.ExpiresAt {
		// Older than ours; nothing to gain from adopting it.
		return nil
	}
	return diskToken
}

// usableDiskToken returns the on-disk token only when it is both newer
// than entryToken and still valid, meaning it can be adopted as-is with
// no exchange at all.
func (s *ConfigStore) usableDiskToken(scope Scope, providerID string, entryToken *oauth.Token) *oauth.Token {
	diskToken := s.newerDiskToken(scope, providerID, entryToken)
	if diskToken == nil || diskToken.IsExpired() {
		return nil
	}
	return diskToken
}

// exchange performs the provider-specific OAuth token exchange. Tests may
// override it via the exchangeToken field; production uses the real
// provider clients.
// The whole entry token is passed, not just the refresh token: Anthropic's
// refresh also compares the current access token against the credentials file
// to detect a peer refresh, so it needs more than the refresh token alone.
func (s *ConfigStore) exchange(ctx context.Context, providerID string, entryToken *oauth.Token) (*oauth.Token, error) {
	if s.exchangeToken != nil {
		return s.exchangeToken(ctx, providerID, entryToken.RefreshToken)
	}
	switch providerID {
	case string(catwalk.InferenceProviderAnthropic):
		return anthropicoauth.RefreshToken(ctx, entryToken)
	case string(catwalk.InferenceProviderOpenAI):
		return openai.RefreshToken(ctx, entryToken.RefreshToken)
	case string(catwalk.InferenceProviderXAI):
		return grok.RefreshToken(ctx, entryToken.RefreshToken)
	default:
		return nil, fmt.Errorf("OAuth refresh not supported for provider %s", providerID)
	}
}

// withRefreshLock runs fn while holding the per-provider cross-process
// refresh lock, so a credential write cannot interleave with a peer's
// token exchange. Acquisition is best effort: when the lock cannot be
// taken in time, fn runs anyway rather than blocking a write the user is
// waiting on.
func (s *ConfigStore) withRefreshLock(providerID string, fn func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), credentialWriteLockDeadline)
	defer cancel()
	release, err := lock.File(ctx, s.refreshLockPath(providerID))
	if err != nil {
		slog.Warn("Writing credentials without the refresh lock", "provider", providerID, "error", err)
		return fn()
	}
	defer release()
	return fn()
}

// refreshLockPath returns the path to the per-provider cross-process refresh
// lock file. Lock files live under a dedicated locks/ subdirectory of the
// data dir so they do not clutter the config directory. The file is created
// on demand by lock.File and is never removed (flock keys on inode, not
// path).
func (s *ConfigStore) refreshLockPath(providerID string) string {
	dir := filepath.Join(filepath.Dir(s.globalDataPath), "locks")
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, fmt.Sprintf("%s.refresh.lock", providerID))
}

// applyToken updates the in-memory provider config with the given token.
func (s *ConfigStore) applyToken(providerConfig ProviderConfig, token *oauth.Token, providerID string) error {
	providerConfig.OAuthToken = token
	// A ChatGPT token is OpenAI's only credential; it is not an API key.
	if providerID != string(catwalk.InferenceProviderOpenAI) {
		providerConfig.APIKey = token.AccessToken
	}
	switch providerID {
	case string(catwalk.InferenceProviderAnthropic):
		providerConfig.SetupAnthropic()
	}
	s.Config().Providers.Set(providerID, providerConfig)
	s.observeCredential(providerConfig)
	return nil
}

// loadTokenFromDisk reads the OAuth token for the given provider from the
// config file on disk. Returns nil if the token is not found or matches the
// current in-memory token.
func (s *ConfigStore) loadTokenFromDisk(scope Scope, providerID string) (*oauth.Token, error) {
	path, err := s.configPath(scope)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	oauthKey := fmt.Sprintf("providers.%s.oauth", providerID)
	oauthResult := gjson.Get(string(data), oauthKey)
	if !oauthResult.Exists() {
		return nil, nil
	}

	var token oauth.Token
	if err := json.Unmarshal([]byte(oauthResult.Raw), &token); err != nil {
		return nil, err
	}

	if token.AccessToken == "" {
		return nil, nil
	}

	return &token, nil
}

// nextRecentModels computes the recent-models list for the given type
// after recording the supplied model at the front, operating on the
// provided config without persisting anything. It returns the new slice
// and whether it differs from cfg's current list. Callers fold the result
// into a clone they are about to publish.
func nextRecentModels(cfg *Config, modelType SelectedModelType, model SelectedModel) ([]SelectedModel, bool) {
	if model.Provider == "" || model.Model == "" {
		return nil, false
	}

	eq := func(a, b SelectedModel) bool {
		return a.Provider == b.Provider && a.Model == b.Model
	}

	entry := SelectedModel{
		Provider: model.Provider,
		Model:    model.Model,
	}

	current := cfg.RecentModels[modelType]
	withoutCurrent := slices.DeleteFunc(slices.Clone(current), func(existing SelectedModel) bool {
		return eq(existing, entry)
	})

	updated := append([]SelectedModel{entry}, withoutCurrent...)
	if len(updated) > maxRecentModelsPerType {
		updated = updated[:maxRecentModelsPerType]
	}

	if slices.EqualFunc(current, updated, eq) {
		return current, false
	}

	return updated, true
}

// NewTestStore creates a ConfigStore for testing purposes.
func NewTestStore(cfg *Config, loadedPaths ...string) *ConfigStore {
	return &ConfigStore{
		config:      cfg,
		loadedPaths: loadedPaths,
		resolver:    IdentityResolver(),
	}
}

// NewTestStoreWithDataPath creates a ConfigStore for testing that
// writes global-scope config (including permission rules, when no
// user config path is set) to the given app data file path.
func NewTestStoreWithDataPath(cfg *Config, globalDataPath string) *ConfigStore {
	return &ConfigStore{
		config:         cfg,
		globalDataPath: globalDataPath,
	}
}

// StalenessResult contains the result of a staleness check.
type StalenessResult struct {
	Dirty   bool
	Changed []string
	Missing []string
	Errors  map[string]error // stat errors by path
}

// ConfigStaleness checks whether any tracked config files have changed on disk
// since the last snapshot. Returns dirty=true if any files changed or went
// missing, along with sorted lists of affected paths. Stat errors are
// captured in Errors map but still treated as non-existence for dirty detection.
func (s *ConfigStore) ConfigStaleness() StalenessResult {
	var result StalenessResult
	result.Errors = make(map[string]error)

	for _, path := range s.trackedConfigPaths {
		snapshot, hadSnapshot := s.snapshots[path]

		info, err := os.Stat(path)
		exists := err == nil && !info.IsDir()

		if err != nil && !os.IsNotExist(err) {
			// Capture permission/IO errors separately from non-existence
			result.Errors[path] = err
			result.Dirty = true
		}

		if !exists {
			if hadSnapshot && snapshot.Exists {
				// File existed before but now missing
				result.Missing = append(result.Missing, path)
				result.Dirty = true
			}
			continue
		}

		// File exists now
		if !hadSnapshot || !snapshot.Exists {
			// File didn't exist before but does now
			result.Changed = append(result.Changed, path)
			result.Dirty = true
			continue
		}

		// Check for content or metadata changes
		if snapshot.Size != info.Size() || snapshot.ModTime != info.ModTime().UnixNano() {
			result.Changed = append(result.Changed, path)
			result.Dirty = true
		}
	}

	// Sort for deterministic output
	slices.Sort(result.Changed)
	slices.Sort(result.Missing)

	return result
}

// RefreshStalenessSnapshot captures fresh snapshots of all tracked config files.
// Call this after reloading config to clear dirty state.
func (s *ConfigStore) RefreshStalenessSnapshot() error {
	if s.snapshots == nil {
		s.snapshots = make(map[string]fileSnapshot)
	}

	for _, path := range s.trackedConfigPaths {
		info, err := os.Stat(path)
		exists := err == nil && !info.IsDir()

		snapshot := fileSnapshot{
			Path:   path,
			Exists: exists,
		}

		if exists {
			snapshot.Size = info.Size()
			snapshot.ModTime = info.ModTime().UnixNano()
		}

		s.snapshots[path] = snapshot
	}

	return nil
}

// CaptureStalenessSnapshot captures snapshots for the given paths, building the
// tracked config paths list. Paths are deduplicated and normalized.
func (s *ConfigStore) CaptureStalenessSnapshot(paths []string) {
	// Build unique set of normalized paths
	seen := make(map[string]struct{})
	for _, p := range paths {
		if p == "" {
			continue
		}
		// Normalize path
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		seen[abs] = struct{}{}
	}

	// Also track workspace and global config paths if set
	if s.workspacePath != "" {
		abs, err := filepath.Abs(s.workspacePath)
		if err == nil {
			seen[abs] = struct{}{}
		}
	}
	if s.globalDataPath != "" {
		abs, err := filepath.Abs(s.globalDataPath)
		if err == nil {
			seen[abs] = struct{}{}
		}
	}

	// Build sorted list for deterministic ordering
	s.trackedConfigPaths = make([]string, 0, len(seen))
	for p := range seen {
		s.trackedConfigPaths = append(s.trackedConfigPaths, p)
	}
	slices.Sort(s.trackedConfigPaths)

	// Capture initial snapshots
	s.RefreshStalenessSnapshot()
}

// captureStalenessSnapshot is an alias for CaptureStalenessSnapshot for internal use.
func (s *ConfigStore) captureStalenessSnapshot(paths []string) {
	s.CaptureStalenessSnapshot(paths)
}

// ReloadFromDisk re-runs the config load/merge flow and updates the in-memory
// config atomically. It rebuilds the staleness snapshot after successful reload.
// The new Config is fully built and validated before it is published, so on
// failure the previous config stays live. Concurrent calls are serialised via
// writeMu.
func (s *ConfigStore) ReloadFromDisk(ctx context.Context) error {
	if s.workingDir == "" {
		return fmt.Errorf("cannot reload: working directory not set")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.reloadFromDiskLocked(ctx)
}

// reloadFromDiskLocked performs the actual reload. Caller must hold writeMu.
func (s *ConfigStore) reloadFromDiskLocked(ctx context.Context) error {
	configPaths := lookupConfigs(s.workingDir)
	cfg, loadedPaths, err := loadFromConfigPaths(configPaths)
	if err != nil {
		return fmt.Errorf("failed to reload config: %w", err)
	}
	rawProjectDir := rawProjectDirectory(cfg)

	// Apply defaults (using existing data directory if set)
	var dataDir string
	if cur := s.Config(); cur != nil && cur.Options != nil {
		dataDir = cur.Options.ProjectDirectory
	}
	cfg.setDefaults(s.workingDir, dataDir)

	// Merge workspace config if present
	workspacePath := filepath.Join(cfg.Options.ProjectDirectory, fmt.Sprintf("%s.json", appName))
	if wsData, err := os.ReadFile(workspacePath); err == nil && len(wsData) > 0 {
		if !json.Valid(wsData) {
			return fmt.Errorf("invalid JSON in config file %s", workspacePath)
		}
		merged, mergeErr := loadFromBytes(append([][]byte{mustMarshalConfig(cfg)}, wsData))
		if mergeErr == nil {
			dataDir := cfg.Options.ProjectDirectory
			*cfg = *merged
			cfg.setDefaults(s.workingDir, dataDir)
			loadedPaths = append(loadedPaths, workspacePath)
		}
	}

	// Re-read the bouncer block from the paths frozen at Load, never from
	// the current env, which project config may have changed. The API key
	// captured at Load is kept for the same reason, so picking up a rotated
	// key needs a restart.
	reloadedBouncer, err := loadBouncerBlock(s.trustedPaths)
	if err != nil {
		return fmt.Errorf("failed to reload config: %w", err)
	}
	if reloadedBouncer != nil && s.bouncerValidator != nil {
		if err := s.bouncerValidator(reloadedBouncer); err != nil {
			return fmt.Errorf("invalid bouncer configuration on reload: %w", err)
		}
	}
	var trustedBouncer *TrustedBouncer
	if reloadedBouncer != nil {
		trustedBouncer = &TrustedBouncer{Config: reloadedBouncer}
		if prev := s.TrustedBouncer(); prev != nil {
			trustedBouncer.APIKey = prev.APIKey
		}
	}
	cfg.applyTrustedBouncer(trustedBouncer)

	trustedUser, err := loadUserSettings(s.trustedPaths)
	if err != nil {
		return fmt.Errorf("failed to reload config: %w", err)
	}
	cfg.applyUserSettings(trustedUser)

	// Validate hooks after all config merging is complete so matcher
	// regexes are recompiled on the reloaded config (mirrors Load).
	if err := cfg.ValidateHooks(); err != nil {
		return fmt.Errorf("invalid hook configuration on reload: %w", err)
	}

	if err := cfg.ValidateMCPAuth(); err != nil {
		return fmt.Errorf("invalid MCP auth configuration on reload: %w", err)
	}
	if err := cfg.ValidateMCPRoutes(); err != nil {
		return fmt.Errorf("invalid MCP route configuration on reload: %w", err)
	}
	if err := cfg.Tools.WebSearch.Validate(); err != nil {
		return fmt.Errorf("invalid tools.web_search configuration on reload: %w", err)
	}

	cfg.applyLoadAdjustments(s.insideWorktree)

	// Preserve runtime overrides
	overrides := s.overrides

	// Reapply model choices made in this instance. The global config file is
	// shared, so it may now name a model a sibling instance selected; a
	// reload triggered by an unrelated write must not swap the user's model
	// mid-session. An external edit to the config still takes effect for any
	// model type this instance never chose.
	maps.Copy(cfg.Models, overrides.Models)

	// Reconfigure providers
	env := env.New()
	resolver := NewShellVariableResolver(env)

	// Apply top-level env vars before configuring providers so variables
	// like AWS_PROFILE are visible to the AWS SDK credential chain.
	cfg.applyEnv(resolver)

	providers, err := Providers(cfg)
	if err != nil {
		return fmt.Errorf("failed to load providers during reload: %w", err)
	}

	if err := cfg.configureProviders(ctx, s, env, resolver, providers); err != nil {
		return fmt.Errorf("failed to configure providers during reload: %w", err)
	}

	// Resolve selected models against the new config BEFORE publishing
	// it. cfg.Models is a plain map, not a csync.Map: writing it after
	// setConfig would race concurrent Config() readers walking the same
	// map (fatal concurrent map read/write). Resolving first also means
	// a resolution failure returns before anything is published, so no
	// rollback is needed for it.
	configured := cfg.IsConfigured()
	if !configured {
		slog.Warn("No providers configured after reload")
	} else {
		resolved, resolveErr := resolveSelectedModels(cfg, providers)
		if resolveErr != nil {
			return fmt.Errorf("failed to configure selected models during reload: %w", resolveErr)
		}
		cfg.Models[SelectedModelTypeLarge] = resolved.Large
		cfg.Models[SelectedModelTypeSmall] = resolved.Small
	}

	// Build the agent roster on the unpublished config so readers never
	// observe an orchestrator-only Agents between publish and rebuild.
	if configured {
		cfg.SetupAgents()
		if s.agentDefaults != nil {
			cfg.Agents = cfg.SetupAgentsWithDefaults(s.agentDefaults)
		}
	}

	s.setConfig(cfg)
	s.setMeta(loadedPaths, resolver, providers, overrides, workspacePath, rawProjectDir)
	s.setTrustedBouncer(trustedBouncer)

	// Rebuild staleness tracking
	s.captureStalenessSnapshot(loadedPaths)

	return nil
}

// rawProjectDirectory returns the project directory the merged config files
// set, before setDefaults resolves it. The deprecated data_directory key
// counts when project_directory is unset, matching setDefaults.
func rawProjectDirectory(c *Config) string {
	if c.Options == nil {
		return ""
	}
	return cmp.Or(c.Options.ProjectDirectory, c.Options.DeprecatedDataDirectory)
}

// autoReload conditionally reloads config from disk after writes.
// It returns nil (no error) for expected skip cases: when auto-reload is
// disabled during load/reload flows, or when working directory is not set
// (e.g., during testing). Only actual reload failures return an error.
func (s *ConfigStore) autoReload(ctx context.Context) error {
	if s.workingDir == "" {
		return nil // Expected skip: working directory not set
	}
	// Skip if a reload is already in progress. This handles both
	// concurrent auto-reloads after parallel writes and re-entrant
	// calls from configureProviders during a reload.
	//
	// Note: if a write completes after the in-progress reload has
	// already read the config file, that write won't be reflected in
	// memory until the next reload. This is acceptable because writes
	// are rare and the next user action or file-watch tick will pick
	// up the change. Callers that need guaranteed fresh state after a
	// write should call ReloadFromDisk explicitly.
	if !s.writeMu.TryLock() {
		return nil
	}
	defer s.writeMu.Unlock()
	return s.reloadFromDiskLocked(ctx)
}
