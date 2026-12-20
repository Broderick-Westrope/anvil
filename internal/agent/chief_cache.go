package agent

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy/providers/anthropic"
)

// The chief sits idle between its leads' reports for longer than
// Anthropic's default five-minute cache, so its turns ask for an hour.
// fantasy can't send a cache TTL yet (charmbracelet/fantasy#487), so a
// turn that wants the hour says so in hourCacheHeader and
// hourCacheTransport writes the TTL into the request body. Delete both once
// a fantasy release takes a TTL.

// longCacheTTL is the cache TTL the chief's turns ask for.
const longCacheTTL = "1h"

// hourCacheHeader marks a request whose cache markers should last an hour.
// It is Anvil's own: hourCacheTransport, on every Anthropic provider,
// removes it before the request leaves the process.
const hourCacheHeader = "X-Anvil-Cache-Ttl"

// cacheWrite1hInputMultiple is what Anthropic bills a write to an
// hour-long cache at, as a multiple of the input price. catwalk's write
// price is the five-minute one (1.25x).
const cacheWrite1hInputMultiple = 2

var (
	fiveMinuteMarker = []byte(`"cache_control":{"type":"ephemeral"}`)
	hourMarker       = []byte(`"cache_control":{"type":"ephemeral","ttl":"1h"}`)
)

// hourCache is the process's hour-long prompt cache for the chief. It is
// usable until the provider rejects the TTL once; from then on the chief's
// turns ask for, and are priced at, the five-minute default.
type hourCache struct {
	rejected atomic.Bool
}

// usable reports whether turns may ask for an hour. A nil cache is never
// usable.
func (c *hourCache) usable() bool {
	return c != nil && !c.rejected.Load()
}

// turnOff stops the hour cache for the process, saying why once.
func (c *hourCache) turnOff(reason string) {
	if c.rejected.CompareAndSwap(false, true) {
		slog.Warn("Chief's hour-long prompt cache is off; using the five-minute default", "reason", reason)
	}
}

// hourCacheTransport gives a request marked with hourCacheHeader an
// hour-long TTL on every cache marker. The SDK writes each marker as
// exactly fiveMinuteMarker, and a quote inside a JSON string is escaped,
// so a byte replace can't touch text. It can match a tool call's input,
// which is sent as a JSON object, but changing a TTL there is harmless.
// Every marker gets the hour, which also meets Anthropic's rule that
// longer TTLs come first.
//
// A 400 to the rewritten request is sent again without the TTL. If that
// one succeeds, the provider refused the TTL, and the hour cache is off
// for the process. So is a marked request with no marker to rewrite,
// which means the SDK's format changed. Either way, steps of a run already
// under way stay priced at the hour rate: an over-read once per process.
type hourCacheTransport struct {
	rt    http.RoundTripper
	cache *hourCache
}

func (t *hourCacheTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get(hourCacheHeader) == "" {
		return t.rt.RoundTrip(req)
	}
	if !t.cache.usable() || req.Body == nil {
		return t.rt.RoundTrip(withBody(req, nil))
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read request body for the hour cache: %w", err)
	}
	long := bytes.ReplaceAll(body, fiveMinuteMarker, hourMarker)
	if bytes.Equal(long, body) {
		t.cache.turnOff("the request had no five-minute cache marker to rewrite")
		return t.rt.RoundTrip(withBody(req, body))
	}
	resp, err := t.rt.RoundTrip(withBody(req, long))
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		return resp, err
	}
	reply, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read rejected hour-cache response: %w", err)
	}
	plain, err := t.rt.RoundTrip(withBody(req, body))
	if err == nil && plain.StatusCode == http.StatusOK {
		t.cache.turnOff("the provider refused the ttl but took the request without it: " + string(reply))
	}
	return plain, err
}

// withBody returns a copy of req without hourCacheHeader, sending body
// when it is non-nil.
func withBody(req *http.Request, body []byte) *http.Request {
	clone := req.Clone(req.Context())
	clone.Header.Del(hourCacheHeader)
	if body != nil {
		clone.Body = io.NopCloser(bytes.NewReader(body))
		clone.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		clone.ContentLength = int64(len(body))
	}
	return clone
}

// cacheTTL returns the TTL a turn on model, in a session with parent
// parentSessionID, asks its cache markers for: longCacheTTL for the
// chief's top-level session on the anthropic provider while the hour cache
// is usable, else the provider's default (""). Only the chief's agent has
// an hour cache; leads and specialists get agents of their own, and a
// child session run through the chief's agent keeps the default too. Every
// other provider keeps it as well, including Bedrock, Vercel and other
// provider IDs on the Anthropic API (MiniMax, custom ones): whether they
// honour an hour-long TTL is unchecked, and pricing their writes at the
// hour rate would then be wrong. With the Anthropic cache disabled no
// markers are sent, so there is no TTL to ask for.
func (a *sessionAgent) cacheTTL(model Model, parentSessionID string) string {
	if !a.hourCache.usable() || parentSessionID != "" || model.Model == nil || anthropicCacheDisabled() {
		return ""
	}
	if model.ModelCfg.Provider != string(catwalk.InferenceProviderAnthropic) || model.Model.Provider() != anthropic.Name {
		return ""
	}
	return longCacheTTL
}

// pricedForCacheTTL returns model with its cache write price set for ttl.
func pricedForCacheTTL(model Model, ttl string) Model {
	if ttl == longCacheTTL && model.CatwalkCfg.CostPer1MIn > 0 {
		model.CatwalkCfg.CostPer1MInCached = cacheWrite1hInputMultiple * model.CatwalkCfg.CostPer1MIn
	}
	return model
}
