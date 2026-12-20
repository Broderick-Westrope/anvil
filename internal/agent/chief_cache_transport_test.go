package agent

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert" //nolint:depguard // Reports failures off the test goroutine, where require would stop the wrong goroutine.
	"github.com/stretchr/testify/require"
)

const fiveMinuteBody = `{"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"say \"cache_control\":{\"type\":\"ephemeral\"}","cache_control":{"type":"ephemeral"}}]}]}`

const hourBody = `{"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":[{"type":"text","text":"say \"cache_control\":{\"type\":\"ephemeral\"}","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`

type hourCacheServer struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []string
	headers []string
}

func newHourCacheServer(t *testing.T, reply func(body string) (int, string)) *hourCacheServer {
	t.Helper()
	s := &hourCacheServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, int64(len(body)), r.ContentLength)
		s.mu.Lock()
		s.bodies = append(s.bodies, string(body))
		s.headers = append(s.headers, r.Header.Get(hourCacheHeader))
		s.mu.Unlock()
		status, text := reply(string(body))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, text)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *hourCacheServer) post(t *testing.T, cache *hourCache, hour bool) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.URL, strings.NewReader(fiveMinuteBody))
	require.NoError(t, err)
	if hour {
		req.Header.Set(hourCacheHeader, hourCacheTTL)
	}
	client := &http.Client{Transport: &hourCacheTransport{rt: http.DefaultTransport, cache: cache, providerID: "anthropic"}}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func replyOK(string) (int, string) { return http.StatusOK, "fine" }

func rejectTTL(body string) (int, string) {
	if strings.Contains(body, `"ttl"`) {
		return http.StatusBadRequest, `{"error":{"message":"unknown field in cache_control"}}`
	}
	return http.StatusOK, "fine"
}

func TestHourCacheTransport(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		hour         bool
		reply        func(string) (int, string)
		wantBodies   []string
		wantStatus   int
		wantReply    string
		wantRejected bool
	}{
		"a request that asks for an hour gets it on every marker, never in a string": {
			hour: true, reply: replyOK,
			wantBodies: []string{hourBody}, wantStatus: http.StatusOK, wantReply: "fine",
		},
		"a request that doesn't ask is sent as it is": {
			reply:      replyOK,
			wantBodies: []string{fiveMinuteBody}, wantStatus: http.StatusOK, wantReply: "fine",
		},
		"a provider that rejects the ttl gets the request again without it": {
			hour: true, reply: rejectTTL,
			wantBodies:   []string{hourBody, fiveMinuteBody},
			wantStatus:   http.StatusOK,
			wantReply:    "fine",
			wantRejected: true,
		},
		"a bad request that isn't about the ttl returns the plain request's answer": {
			hour: true,
			reply: func(string) (int, string) {
				return http.StatusBadRequest, `{"type":"error","error":{"message":"prompt is too long"}}`
			},
			wantBodies: []string{hourBody, fiveMinuteBody},
			wantStatus: http.StatusBadRequest,
			wantReply:  `{"type":"error","error":{"message":"prompt is too long"}}`,
		},
		"a resend that fails for another reason keeps the hour": {
			hour: true,
			reply: func(body string) (int, string) {
				if strings.Contains(body, `"ttl"`) {
					return http.StatusBadRequest, "bad"
				}
				return 529, "overloaded"
			},
			wantBodies: []string{hourBody, fiveMinuteBody},
			wantStatus: 529,
			wantReply:  "overloaded",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newHourCacheServer(t, tt.reply)
			cache := &hourCache{}

			status, reply := server.post(t, cache, tt.hour)

			require.Equal(t, tt.wantStatus, status)
			require.Equal(t, tt.wantReply, reply)
			require.Equal(t, tt.wantBodies, server.bodies)
			for _, header := range server.headers {
				require.Empty(t, header, "the hour-cache header is Anvil's own and never leaves the process")
			}
			require.Equal(t, !tt.wantRejected, cache.usable())
		})
	}
}

func TestHourCacheTransportStopsAskingOnceRejected(t *testing.T) {
	t.Parallel()
	server := newHourCacheServer(t, rejectTTL)
	cache := &hourCache{}

	server.post(t, cache, true)
	server.post(t, cache, true)

	require.Equal(t, []string{hourBody, fiveMinuteBody, fiveMinuteBody}, server.bodies)
}

func TestHourCacheTransportResendsTheRewrittenBody(t *testing.T) {
	t.Parallel()
	var got bytes.Buffer
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.NotNil(t, req.GetBody, "SDK retries reset the body through GetBody")
		body, err := req.GetBody()
		require.NoError(t, err)
		_, err = io.Copy(&got, body)
		require.NoError(t, err)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://anthropic.test", strings.NewReader(fiveMinuteBody))
	require.NoError(t, err)
	req.Header.Set(hourCacheHeader, hourCacheTTL)

	resp, err := (&hourCacheTransport{rt: rt, cache: &hourCache{}, providerID: "anthropic"}).RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, hourBody, got.String())
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHourCacheTransportTurnsOffWithoutAMarkerToRewrite(t *testing.T) {
	t.Parallel()
	server := newHourCacheServer(t, replyOK)
	cache := &hourCache{}
	client := &http.Client{Transport: &hourCacheTransport{rt: http.DefaultTransport, cache: cache, providerID: "anthropic"}}
	const unmarked = `{"system":[{"type":"text","text":"sys","cache_control":{"ttl":"5m","type":"ephemeral"}}]}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader(unmarked))
	require.NoError(t, err)
	req.Header.Set(hourCacheHeader, hourCacheTTL)

	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, []string{unmarked}, server.bodies)
	require.Equal(t, []string{""}, server.headers)
	require.False(t, cache.usable(), "an SDK that writes markers another way would otherwise be priced at the hour rate")
}

// TestHourCacheTransportOnlyOnAnthropic covers a chief whose model moved to
// another Anthropic-type provider mid-run: its requests still carry the
// header, which is dropped without asking that provider for an hour.
func TestHourCacheTransportOnlyOnAnthropic(t *testing.T) {
	t.Parallel()
	server := newHourCacheServer(t, replyOK)
	cache := &hourCache{}
	client := &http.Client{Transport: &hourCacheTransport{rt: http.DefaultTransport, cache: cache, providerID: "minimax"}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader(fiveMinuteBody))
	require.NoError(t, err)
	req.Header.Set(hourCacheHeader, hourCacheTTL)

	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, []string{fiveMinuteBody}, server.bodies)
	require.Equal(t, []string{""}, server.headers)
	require.True(t, cache.usable())
}
