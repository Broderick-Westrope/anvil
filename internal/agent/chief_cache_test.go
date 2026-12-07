package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// cacheWritingAnthropicServer answers every Messages API call with a short
// text reply whose usage reports cacheWrite tokens written to the cache,
// and records the cache_control markers of each request for model.
type cacheWritingAnthropicServer struct {
	*httptest.Server
	mu      sync.Mutex
	markers []map[string]any
}

// cacheMarkers is where a Messages API request carries cache markers that
// Anvil places itself: the system prompt and the last tool.
type cacheMarkers struct {
	Model  string `json:"model"`
	System []struct {
		CacheControl map[string]any `json:"cache_control"`
	} `json:"system"`
	Tools []struct {
		CacheControl map[string]any `json:"cache_control"`
	} `json:"tools"`
}

func newCacheWritingAnthropicServer(t *testing.T, model string, cacheWrite int) *cacheWritingAnthropicServer {
	t.Helper()
	s := &cacheWritingAnthropicServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req cacheMarkers
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		usage := `{"input_tokens":10,"output_tokens":0}`
		if req.Model == model {
			split := `"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":0`
			s.mu.Lock()
			for _, block := range req.System {
				if block.CacheControl != nil {
					s.markers = append(s.markers, block.CacheControl)
					if block.CacheControl["ttl"] == "1h" {
						split = `"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":%d`
					}
				}
			}
			for _, tool := range req.Tools {
				if tool.CacheControl != nil {
					s.markers = append(s.markers, tool.CacheControl)
				}
			}
			s.mu.Unlock()
			usage = fmt.Sprintf(`{"input_tokens":10,"cache_creation_input_tokens":%d,"cache_creation":{`+split+`},"output_tokens":0}`, cacheWrite, cacheWrite)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range [][2]string{
			{"message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"usage":%s}}`, req.Model, usage)},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev[0], ev[1])
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *cacheWritingAnthropicServer) recordedMarkers() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.markers...)
}

// TestTheChiefKeepsItsCacheForAnHour runs one turn through a real
// coordinator on Anthropic's API and checks the cache markers the turn
// sends and the price its cache writes are charged at. The chief sits idle
// between leads' reports for longer than the default five minutes, so its
// markers ask for an hour, and those writes cost twice the input price
// rather than catwalk's five-minute write price.
type cacheCase struct {
	providerID      string
	chief           bool
	wantMarker      map[string]any
	wantPolicy      string
	wantSplit       map[string]int64
	wantWritePrice  float64
	wantSessionCost float64
}

func withProvider(c cacheCase, providerID string, chief bool) cacheCase {
	c.providerID = providerID
	c.chief = chief
	return c
}

func TestTheChiefKeepsItsCacheForAnHour(t *testing.T) {
	t.Parallel()
	const (
		largeModel   = "claude-cache-large"
		smallModel   = "claude-cache-small"
		cacheWrite   = 100_000
		priceInput   = 4.0
		price5mWrite = 5.0
	)
	fiveMinutes := cacheCase{
		wantMarker:      map[string]any{"type": "ephemeral"},
		wantPolicy:      cachePolicyAnthropicEphemeral,
		wantSplit:       map[string]int64{"cache_write_5m_tokens": cacheWrite, "cache_write_1h_tokens": 0},
		wantWritePrice:  price5mWrite,
		wantSessionCost: (cacheWrite*price5mWrite + 10*priceInput) / 1e6,
	}
	tests := map[string]cacheCase{
		"ordinary session on Anthropic": withProvider(fiveMinutes, "anthropic", false),
		"chief on Anthropic": {
			providerID:      "anthropic",
			chief:           true,
			wantMarker:      map[string]any{"type": "ephemeral", "ttl": "1h"},
			wantPolicy:      cachePolicyAnthropicEphemeral1h,
			wantSplit:       map[string]int64{"cache_write_5m_tokens": 0, "cache_write_1h_tokens": cacheWrite},
			wantWritePrice:  2 * priceInput,
			wantSessionCost: (cacheWrite*2*priceInput + 10*priceInput) / 1e6,
		},
		// Other providers built on the Anthropic API, such as MiniMax or a
		// custom base URL, may not honour the TTL or bill it at this rate.
		"chief on another Anthropic-type provider": withProvider(fiveMinutes, "other-anthropic", true),
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			server := newCacheWritingAnthropicServer(t, largeModel, cacheWrite)

			cfg, err := config.Init(env.workingDir, "", false)
			require.NoError(t, err)
			cfg.Config().Providers.Set(tt.providerID, config.ProviderConfig{
				ID: tt.providerID, Type: catwalk.TypeAnthropic, APIKey: "dummy-api-key", BaseURL: server.URL,
				Models: []catwalk.Model{
					{ID: largeModel, ContextWindow: 200000, DefaultMaxTokens: 1024, CostPer1MIn: priceInput, CostPer1MInCached: price5mWrite},
					{ID: smallModel, ContextWindow: 200000, DefaultMaxTokens: 1024},
				},
			})
			cfg.Config().Models = map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {Provider: tt.providerID, Model: largeModel},
				config.SelectedModelTypeSmall: {Provider: tt.providerID, Model: smallModel},
			}

			sess, err := env.sessions.Create(t.Context(), "Session", env.workingDir)
			require.NoError(t, err)
			if tt.chief {
				require.NoError(t, env.sessions.(session.LeadStore).MarkChiefSession(t.Context(), sess.ID))
				cfg.Overrides().ChiefSessionID = sess.ID
			}

			coord, err := NewCoordinator(t.Context(), cfg, env.sessions, env.messages, env.permissions,
				*env.filetracker, nil, nil, nil, nil, nil, nil, env.usage)
			require.NoError(t, err)
			t.Cleanup(coord.(*coordinator).WaitBackgroundJobs)
			_, err = coord.Run(t.Context(), sess.ID, "hello")
			require.NoError(t, err)

			markers := server.recordedMarkers()
			require.NotEmpty(t, markers)
			for _, marker := range markers {
				require.Equal(t, tt.wantMarker, marker)
			}

			got, err := env.sessions.Get(t.Context(), sess.ID)
			require.NoError(t, err)
			require.InDelta(t, tt.wantSessionCost, got.Cost, 1e-9)

			require.NoError(t, env.usage.Close(t.Context()))
			var writePrice float64
			var policy, raw string
			require.NoError(t, env.conn.QueryRowContext(t.Context(),
				`SELECT price_cache_write, cache_policy, raw_usage FROM step_usage WHERE kind = 'turn' AND model = ?`, largeModel).Scan(&writePrice, &policy, &raw))
			require.Equal(t, tt.wantWritePrice, writePrice)
			require.Equal(t, tt.wantPolicy, policy)
			var recorded struct {
				Extra map[string]int64 `json:"extra"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &recorded))
			require.Equal(t, tt.wantSplit, recorded.Extra)
		})
	}
}
