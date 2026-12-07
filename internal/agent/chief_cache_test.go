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

// cacheMarked is any part of a Messages API request that can carry a
// cache marker.
type cacheMarked struct {
	CacheControl map[string]any `json:"cache_control"`
}

// cacheMarkedRequest holds the parts of a Messages API request where
// Anvil places cache markers: the system prompt, the last tool and the
// last messages.
type cacheMarkedRequest struct {
	Model    string        `json:"model"`
	System   []cacheMarked `json:"system"`
	Tools    []cacheMarked `json:"tools"`
	Messages []struct {
		Content []cacheMarked `json:"content"`
	} `json:"messages"`
}

// markers returns every cache marker in r.
func (r cacheMarkedRequest) markers() []map[string]any {
	parts := append(append([]cacheMarked(nil), r.System...), r.Tools...)
	for _, msg := range r.Messages {
		parts = append(parts, msg.Content...)
	}
	var out []map[string]any
	for _, part := range parts {
		if part.CacheControl != nil {
			out = append(out, part.CacheControl)
		}
	}
	return out
}

// cacheWritingAnthropicServer answers every Messages API call with a short
// text reply. For model, it records the request's cache markers and reports
// cacheWrite tokens written to the cache, all at the TTL the markers asked
// for, as Anthropic does when every marker in a request has the same TTL.
type cacheWritingAnthropicServer struct {
	*httptest.Server
	mu      sync.Mutex
	markers []map[string]any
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
		var req cacheMarkedRequest
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		usage := `{"input_tokens":10,"output_tokens":0}`
		if req.Model == model {
			markers := req.markers()
			s.mu.Lock()
			s.markers = append(s.markers, markers...)
			s.mu.Unlock()
			written5m, written1h := cacheWrite, 0
			if len(markers) > 0 && markers[0]["ttl"] == "1h" {
				written5m, written1h = 0, cacheWrite
			}
			usage = fmt.Sprintf(`{"input_tokens":10,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d},"output_tokens":0}`,
				cacheWrite, written5m, written1h)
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
// coordinator and checks the cache markers the turn sends, the price its
// cache writes are charged at, and what step_usage records. The chief sits
// idle between leads' reports for longer than the default five minutes,
// so its turns on the anthropic provider ask for an hour, and those writes
// cost twice the input price rather than catwalk's five-minute write
// price. Other sessions and providers keep the five-minute default.
func TestTheChiefKeepsItsCacheForAnHour(t *testing.T) {
	t.Parallel()
	const (
		largeModel   = "claude-cache-large"
		smallModel   = "claude-cache-small"
		cacheWrite   = 100_000
		priceInput   = 4.0
		price5mWrite = 5.0
	)
	fiveMinuteMarker := map[string]any{"type": "ephemeral"}
	fiveMinuteCost := (cacheWrite*price5mWrite + 10*priceInput) / 1e6
	fiveMinuteSplit := map[string]int64{"cache_write_5m_tokens": cacheWrite, "cache_write_1h_tokens": 0}
	tests := map[string]struct {
		providerID string
		// chiefProcess runs the coordinator as the chief, with target
		// "chief" (its session) or "lead" (a child of it).
		chiefProcess    bool
		target          string
		wantMarker      map[string]any
		wantPolicy      string
		wantSplit       map[string]int64
		wantWritePrice  float64
		wantSessionCost float64
	}{
		"ordinary session": {
			providerID:      "anthropic",
			target:          "chief",
			wantMarker:      fiveMinuteMarker,
			wantPolicy:      cachePolicyAnthropicEphemeral,
			wantSplit:       fiveMinuteSplit,
			wantWritePrice:  price5mWrite,
			wantSessionCost: fiveMinuteCost,
		},
		"chief": {
			providerID:      "anthropic",
			chiefProcess:    true,
			target:          "chief",
			wantMarker:      map[string]any{"type": "ephemeral", "ttl": "1h"},
			wantPolicy:      cachePolicyAnthropicEphemeral1h,
			wantSplit:       map[string]int64{"cache_write_5m_tokens": 0, "cache_write_1h_tokens": cacheWrite},
			wantWritePrice:  cacheWrite1hInputMultiple * priceInput,
			wantSessionCost: (cacheWrite*cacheWrite1hInputMultiple*priceInput + 10*priceInput) / 1e6,
		},
		"a lead run in the chief's process": {
			providerID:      "anthropic",
			chiefProcess:    true,
			target:          "lead",
			wantMarker:      fiveMinuteMarker,
			wantPolicy:      cachePolicyAnthropicEphemeral,
			wantSplit:       fiveMinuteSplit,
			wantWritePrice:  price5mWrite,
			wantSessionCost: fiveMinuteCost,
		},
		// Other provider IDs on the Anthropic API, such as MiniMax or a
		// custom one, may not honour the TTL or bill it at this rate.
		"chief on another Anthropic-type provider": {
			providerID:      "other-anthropic",
			chiefProcess:    true,
			target:          "chief",
			wantMarker:      fiveMinuteMarker,
			wantPolicy:      cachePolicyAnthropicEphemeral,
			wantSplit:       fiveMinuteSplit,
			wantWritePrice:  price5mWrite,
			wantSessionCost: fiveMinuteCost,
		},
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

			chief, err := env.sessions.Create(t.Context(), "Chief", env.workingDir)
			require.NoError(t, err)
			if tt.chiefProcess {
				require.NoError(t, env.sessions.(session.LeadStore).MarkChiefSession(t.Context(), chief.ID))
				cfg.Overrides().ChiefSessionID = chief.ID
			}
			target := chief.ID
			if tt.target == "lead" {
				target = newTestChild(t, env, chief.ID)
			}

			coord, err := NewCoordinator(t.Context(), cfg, env.sessions, env.messages, env.permissions,
				*env.filetracker, nil, nil, nil, nil, nil, nil, env.usage)
			require.NoError(t, err)
			t.Cleanup(coord.(*coordinator).WaitBackgroundJobs)
			_, err = coord.Run(t.Context(), target, "hello")
			require.NoError(t, err)

			markers := server.recordedMarkers()
			// The system prompt, the last tool and the user message.
			require.GreaterOrEqual(t, len(markers), 3)
			for _, marker := range markers {
				require.Equal(t, tt.wantMarker, marker)
			}

			got, err := env.sessions.Get(t.Context(), target)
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
