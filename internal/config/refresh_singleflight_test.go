package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/csync"
	"github.com/Broderick-Westrope/anvil/internal/oauth"
	"github.com/stretchr/testify/require"
)

// writeTokenToDisk persists token as the hyper provider credential in the
// config file at path, mimicking what another Anvil instance would leave
// behind after a successful refresh.
func writeTokenToDisk(t *testing.T, path string, token *oauth.Token) {
	t.Helper()
	configContent := fmt.Sprintf(`{
		"providers": {
			"hyper": {
				"api_key": %q,
				"oauth": {
					"access_token": %q,
					"refresh_token": %q,
					"expires_in": %d,
					"expires_at": %d
				}
			}
		}
	}`, token.AccessToken, token.AccessToken, token.RefreshToken, token.ExpiresIn, token.ExpiresAt)
	require.NoError(t, os.WriteFile(path, []byte(configContent), 0o600))
}

// newRefreshTestStore builds a ConfigStore whose hyper provider holds an
// expired OAuth token, persisted both in memory and on disk at configPath.
// Stores that share a configPath also share the per-provider refresh lock,
// which lets a single test process faithfully simulate two Anvil instances:
// lock.File opens a fresh descriptor per call, so two stores block each
// other on the same lock file exactly as two processes would.
func newRefreshTestStore(t *testing.T, configPath string, exchange func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error)) *ConfigStore {
	t.Helper()

	expired := &oauth.Token{
		AccessToken:  "at0",
		RefreshToken: "rt0",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(-time.Hour).Unix(),
	}
	writeTokenToDisk(t, configPath, expired)

	providers := csync.NewMap[string, ProviderConfig]()
	providers.Set("hyper", ProviderConfig{
		ID:         "hyper",
		Name:       "Hyper",
		APIKey:     expired.AccessToken,
		OAuthToken: expired,
	})

	// workingDir is intentionally left empty so autoReload is skipped
	// after SetConfigFields writes the token to disk. The test measures
	// in-memory singleflight behaviour, not the reload path.
	return &ConfigStore{
		config:         &Config{Providers: providers},
		globalDataPath: configPath,
		exchangeToken:  exchange,
	}
}

// TestRefreshOAuthToken_InProcessSingleFlight verifies that a storm of
// concurrent refresh calls for the same provider collapses into a single
// token exchange.
func TestRefreshOAuthToken_InProcessSingleFlight(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")

	var exchanges atomic.Int64
	store := newRefreshTestStore(t, configPath, func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error) {
		exchanges.Add(1)
		time.Sleep(50 * time.Millisecond) // hold the flight open so peers join
		return &oauth.Token{
			AccessToken:  "at1",
			RefreshToken: "rt1",
			ExpiresIn:    3600,
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		}, nil
	})

	const goroutines = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, goroutines)
	for range goroutines {
		wg.Go(func() {
			<-start
			errs <- store.RefreshOAuthToken(context.Background(), ScopeGlobal, "hyper")
		})
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int64(1), exchanges.Load(), "concurrent refreshes should collapse into one exchange")

	pc, ok := store.config.Providers.Get("hyper")
	require.True(t, ok)
	require.Equal(t, "at1", pc.OAuthToken.AccessToken)
	require.Equal(t, "rt1", pc.OAuthToken.RefreshToken)
}

// TestRefreshOAuthToken_CrossProcessAdopt verifies that when two instances
// share a credential, only one performs the token exchange and the other
// adopts the rotated token from disk rather than reusing the consumed
// refresh token. The fake exchange models a rotating provider: reusing a
// refresh token it has already rotated returns an error, so a second
// exchange would be observable as a failure.
func TestRefreshOAuthToken_CrossProcessAdopt(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")

	var (
		mu          sync.Mutex
		current     = "rt0" // the only refresh token the server will accept
		exchanges   atomic.Int64
		reuseErrors atomic.Int64
	)
	exchange := func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error) {
		mu.Lock()
		defer mu.Unlock()
		if refreshToken != current {
			reuseErrors.Add(1)
			return nil, fmt.Errorf("refresh token revoked")
		}
		exchanges.Add(1)
		time.Sleep(50 * time.Millisecond) // hold the lock so the peer must wait
		current = "rt1"
		return &oauth.Token{
			AccessToken:  "at1",
			RefreshToken: "rt1",
			ExpiresIn:    3600,
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		}, nil
	}

	// Two stores sharing the same config file and refresh lock = two
	// "processes".
	a := newRefreshTestStore(t, configPath, exchange)
	b := newRefreshTestStore(t, configPath, exchange)

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, 2)
	for _, s := range []*ConfigStore{a, b} {
		wg.Go(func() {
			<-start
			errs <- s.RefreshOAuthToken(context.Background(), ScopeGlobal, "hyper")
		})
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	require.Equal(t, int64(1), exchanges.Load(), "only one instance should exchange")
	require.Equal(t, int64(0), reuseErrors.Load(), "no instance should reuse a rotated refresh token")

	// Both instances converge on the rotated token.
	for name, s := range map[string]*ConfigStore{"a": a, "b": b} {
		pc, ok := s.config.Providers.Get("hyper")
		require.True(t, ok, name)
		require.Equal(t, "at1", pc.OAuthToken.AccessToken, name)
		require.Equal(t, "rt1", pc.OAuthToken.RefreshToken, name)
	}
}

// rotatingExchange models a provider that rotates refresh tokens and
// revokes the previous one: presenting anything other than the currently
// live refresh token fails the way a real reuse-detecting server would.
// Tokens are handed out as at<n>/rt<n> starting at next. The returned
// counters report successful exchanges and reuse attempts.
func rotatingExchange(live string, next int) (exchange func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error), exchanges, reuse *atomic.Int64) {
	var (
		mu        sync.Mutex
		exchanged atomic.Int64
		reused    atomic.Int64
	)
	return func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error) {
		mu.Lock()
		defer mu.Unlock()
		if refreshToken != live {
			reused.Add(1)
			return nil, &oauth.TokenExchangeError{StatusCode: 400, Body: `{"error":"invalid_grant"}`}
		}
		exchanged.Add(1)
		token := &oauth.Token{
			AccessToken:  fmt.Sprintf("at%d", next),
			RefreshToken: fmt.Sprintf("rt%d", next),
			ExpiresIn:    3600,
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		}
		live = token.RefreshToken
		next++
		return token, nil
	}, &exchanged, &reused
}

// TestRefreshOAuthToken_StalePeerBorrowsRotatedRefreshToken covers the
// instance that has been idle while a peer rotated the credential several
// times. Its own refresh token is long dead, and the token on disk has
// itself aged out, so there is nothing to adopt outright. The stale
// instance must still recover by exchanging with the refresh token from
// disk rather than presenting its own revoked one, which would revoke the
// whole token family and force the user to log in again.
func TestRefreshOAuthToken_StalePeerBorrowsRotatedRefreshToken(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")
	exchange, exchanges, reuse := rotatingExchange("rt3", 4)
	store := newRefreshTestStore(t, configPath, exchange)

	// Disk holds the peer's third rotation, whose access token has also
	// expired. In memory we are still back on the original credential.
	writeTokenToDisk(t, configPath, &oauth.Token{
		AccessToken:  "at3",
		RefreshToken: "rt3",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(-time.Minute).Unix(),
	})

	require.NoError(t, store.RefreshOAuthToken(context.Background(), ScopeGlobal, "hyper"))
	require.Equal(t, int64(1), exchanges.Load())
	require.Equal(t, int64(0), reuse.Load(), "must not present its own revoked refresh token")

	pc, ok := store.config.Providers.Get("hyper")
	require.True(t, ok)
	require.Equal(t, "at4", pc.OAuthToken.AccessToken)
	require.Equal(t, "rt4", pc.OAuthToken.RefreshToken)
	require.Equal(t, "at4", pc.APIKey)
}

// TestRefreshOAuthToken_AdoptsFresherDiskToken verifies that an instance
// whose in-memory credential has aged out adopts a peer's still-valid
// token from disk without spending an exchange at all.
func TestRefreshOAuthToken_AdoptsFresherDiskToken(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")
	exchange, exchanges, _ := rotatingExchange("rt9", 10)
	store := newRefreshTestStore(t, configPath, exchange)

	writeTokenToDisk(t, configPath, &oauth.Token{
		AccessToken:  "at9",
		RefreshToken: "rt9",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	})

	require.NoError(t, store.RefreshOAuthToken(context.Background(), ScopeGlobal, "hyper"))
	require.Equal(t, int64(0), exchanges.Load(), "a usable peer token needs no exchange")

	pc, ok := store.config.Providers.Get("hyper")
	require.True(t, ok)
	require.Equal(t, "at9", pc.OAuthToken.AccessToken)
	require.Equal(t, "at9", pc.APIKey)
}

// TestRefreshOAuthToken_IgnoresOlderDiskToken guards against walking
// backwards: a config file holding an older credential than the one we
// already have must not be adopted or borrowed from.
func TestRefreshOAuthToken_IgnoresOlderDiskToken(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")
	exchange, exchanges, reuse := rotatingExchange("rt0", 1)
	store := newRefreshTestStore(t, configPath, exchange)

	writeTokenToDisk(t, configPath, &oauth.Token{
		AccessToken:  "ancient",
		RefreshToken: "ancient-rt",
		ExpiresIn:    3600,
		ExpiresAt:    time.Now().Add(-24 * time.Hour).Unix(),
	})

	require.NoError(t, store.RefreshOAuthToken(context.Background(), ScopeGlobal, "hyper"))
	require.Equal(t, int64(1), exchanges.Load())
	require.Equal(t, int64(0), reuse.Load())

	pc, ok := store.config.Providers.Get("hyper")
	require.True(t, ok)
	require.Equal(t, "rt1", pc.OAuthToken.RefreshToken)
}

// TestRefreshRejectedOAuthToken_ExchangesOnlyWhileTheRejectedTokenIsLive
// replays the 20 Dec failure: two sessions hold the same expired token and
// get a 401 seconds apart. Each exchange revokes the token before it, so
// the second session's refresh must adopt the first one's token, not
// exchange again and revoke it.
func TestRefreshRejectedOAuthToken_ExchangesOnlyWhileTheRejectedTokenIsLive(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")
	var exchanges atomic.Int64
	store := newRefreshTestStore(t, configPath, func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error) {
		n := exchanges.Add(1)
		return &oauth.Token{
			AccessToken:  fmt.Sprintf("at%d", n),
			RefreshToken: fmt.Sprintf("rt%d", n),
			ExpiresIn:    3600,
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		}, nil
	})
	live := func() string {
		pc, ok := store.config.Providers.Get("hyper")
		require.True(t, ok)
		return pc.OAuthToken.AccessToken
	}

	require.NoError(t, store.RefreshRejectedOAuthToken(t.Context(), ScopeGlobal, "hyper", "at0"))
	require.Equal(t, "at1", live())

	require.NoError(t, store.RefreshRejectedOAuthToken(t.Context(), ScopeGlobal, "hyper", "at0"))
	require.Equal(t, int64(1), exchanges.Load(), "at0 was already replaced, so a second exchange would only revoke at1")
	require.Equal(t, "at1", live())

	require.NoError(t, store.RefreshRejectedOAuthToken(t.Context(), ScopeGlobal, "hyper", "at1"))
	require.Equal(t, int64(2), exchanges.Load(), "a rejected live token is refreshed")
	require.Equal(t, "at2", live())
}

// TestRefreshRejectedOAuthToken_ConcurrentRejectionsExchangeOnce checks
// that sessions rejected with the same token at once share one exchange.
func TestRefreshRejectedOAuthToken_ConcurrentRejectionsExchangeOnce(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")
	var exchanges atomic.Int64
	store := newRefreshTestStore(t, configPath, func(ctx context.Context, providerID, refreshToken string) (*oauth.Token, error) {
		exchanges.Add(1)
		time.Sleep(20 * time.Millisecond)
		return &oauth.Token{AccessToken: "at1", RefreshToken: "rt1", ExpiresIn: 3600, ExpiresAt: time.Now().Add(time.Hour).Unix()}, nil
	})

	const calls = 10
	var wg sync.WaitGroup
	errs := make(chan error, calls)
	for i := range calls {
		wg.Go(func() {
			// Staggered so later calls start after the flight ended.
			time.Sleep(time.Duration(i) * 5 * time.Millisecond)
			errs <- store.RefreshRejectedOAuthToken(context.Background(), ScopeGlobal, "hyper", "at0")
		})
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int64(1), exchanges.Load())
}

func TestRefreshRejectedOAuthToken_RefreshesWithoutAnOAuthLogin(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "anvil.json")
	store := newRefreshTestStore(t, configPath, nil)
	store.config.Providers.Set("hyper", ProviderConfig{ID: "hyper"})

	err := store.RefreshRejectedOAuthToken(t.Context(), ScopeGlobal, "hyper", "at0")

	require.ErrorContains(t, err, "does not have an OAuth token", "with no login to compare against, the refresh path reports why it can't")
}

func TestOAuthAccessToken(t *testing.T) {
	t.Parallel()
	require.Empty(t, ProviderConfig{}.OAuthAccessToken())
	require.Equal(t, "at0", ProviderConfig{OAuthToken: &oauth.Token{AccessToken: "at0"}}.OAuthAccessToken())
}
