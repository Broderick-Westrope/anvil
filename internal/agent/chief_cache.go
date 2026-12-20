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

// Fantasy can't send a cache TTL yet
// (https://github.com/charmbracelet/fantasy/pull/487), so a turn that wants
// the hour says so in hourCacheHeader and hourCacheTransport writes the TTL
// into the request body. Delete both once a fantasy release takes a TTL.
const longCacheTTL = "1h"

const hourCacheHeader = "X-Anvil-Cache-Ttl"

// cacheWrite1hInputMultiple is what Anthropic bills a write to an
// hour-long cache at, as a multiple of the input price. catwalk's write
// price is the five-minute one (1.25x).
const cacheWrite1hInputMultiple = 2

var (
	fiveMinuteMarker = []byte(`"cache_control":{"type":"ephemeral"}`)
	hourMarker       = []byte(`"cache_control":{"type":"ephemeral","ttl":"1h"}`)
)

type hourCache struct {
	rejected atomic.Bool
}

func (c *hourCache) usable() bool {
	return c != nil && !c.rejected.Load()
}

func (c *hourCache) turnOff(reason string) {
	if c.rejected.CompareAndSwap(false, true) {
		slog.Warn("Chief's hour-long prompt cache is off; using the five-minute default", "reason", reason)
	}
}

// The SDK writes each cache marker as exactly fiveMinuteMarker, and JSON
// escapes a quote inside a string, so the byte replace can't touch text.
// Anthropic wants longer TTLs before shorter ones, which giving every
// marker the hour meets.
type hourCacheTransport struct {
	rt    http.RoundTripper
	cache *hourCache
}

func (t *hourCacheTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get(hourCacheHeader) == "" {
		return t.rt.RoundTrip(req)
	}
	if !t.cache.usable() || req.Body == nil {
		return t.rt.RoundTrip(withoutHourHeader(req, nil))
	}
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read request body for the hour cache: %w", err)
	}
	long := bytes.ReplaceAll(body, fiveMinuteMarker, hourMarker)
	if bytes.Equal(long, body) {
		t.cache.turnOff("the request had no five-minute cache marker to rewrite")
		return t.rt.RoundTrip(withoutHourHeader(req, body))
	}
	resp, err := t.rt.RoundTrip(withoutHourHeader(req, long))
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		return resp, err
	}
	reply, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("read rejected hour-cache response: %w", err)
	}
	plain, err := t.rt.RoundTrip(withoutHourHeader(req, body))
	if err == nil && plain.StatusCode == http.StatusOK {
		t.cache.turnOff("the provider refused the ttl but took the request without it: " + string(reply))
	}
	return plain, err
}

func withoutHourHeader(req *http.Request, body []byte) *http.Request {
	clone := req.Clone(req.Context())
	clone.Header.Del(hourCacheHeader)
	if body != nil {
		clone.Body = io.NopCloser(bytes.NewReader(body))
		clone.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		clone.ContentLength = int64(len(body))
	}
	return clone
}

func (a *sessionAgent) cacheTTL(model Model, parentSessionID string) string {
	if !a.hourCache.usable() || parentSessionID != "" || model.Model == nil || anthropicCacheDisabled() {
		return ""
	}
	if model.ModelCfg.Provider != string(catwalk.InferenceProviderAnthropic) || model.Model.Provider() != anthropic.Name {
		return ""
	}
	return longCacheTTL
}

func pricedForCacheTTL(model Model, ttl string) Model {
	if ttl == longCacheTTL && model.CatwalkCfg.CostPer1MIn > 0 {
		model.CatwalkCfg.CostPer1MInCached = cacheWrite1hInputMultiple * model.CatwalkCfg.CostPer1MIn
	}
	return model
}
