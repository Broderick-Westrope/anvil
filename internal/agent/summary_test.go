package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// TestSummarizeFailure covers the failed summaries the provider fixture in
// run_integration_test.go can't script: a failure after reasoning and text
// have streamed, a canceled request that fails with an unrelated error,
// and a live request whose stream fails with context.Canceled.
func TestSummarizeFailure(t *testing.T) {
	t.Parallel()
	streamed := []fantasy.StreamPart{
		{Type: fantasy.StreamPartTypeReasoningStart, ID: "r"},
		{Type: fantasy.StreamPartTypeReasoningDelta, ID: "r", Delta: "Thinking."},
		{Type: fantasy.StreamPartTypeReasoningEnd, ID: "r", ProviderMetadata: fantasy.ProviderMetadata{
			anthropic.Name: &anthropic.ReasoningOptionMetadata{Signature: "sig"},
		}},
		{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
		{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "Partial summary."},
		{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
	}
	badRequest := &fantasy.ProviderError{Title: "bad request", Message: "nope", StatusCode: http.StatusBadRequest}
	tests := map[string]struct {
		// fail returns the error that ends the stream after the streamed
		// parts. cancel cancels the summarize context.
		fail     func(cancel context.CancelFunc) error
		wantErr  error
		abandons bool
	}{
		"provider error keeps what streamed": {
			fail:    func(context.CancelFunc) error { return badRequest },
			wantErr: badRequest,
		},
		"canceled context drops the placeholder": {
			fail: func(cancel context.CancelFunc) error {
				cancel()
				return errors.New("stream broke")
			},
			abandons: true,
		},
		"canceled error drops the placeholder": {
			fail:     func(context.CancelFunc) error { return fmt.Errorf("stream: %w", context.Canceled) },
			abandons: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
				return append(slices.Clone(streamed), fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: tt.fail(cancel)}), nil
			}}
			m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
			a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
			sessionID, leafID := sessionWithUserMessage(t, env)

			err := a.summarizeOwned(ctx, sessionID, nil)
			require.Error(t, err)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}

			sess, getErr := env.sessions.Get(t.Context(), sessionID)
			require.NoError(t, getErr)
			msgs, listErr := env.messages.List(t.Context(), sessionID)
			require.NoError(t, listErr)
			idx := slices.IndexFunc(msgs, func(m message.Message) bool { return m.MessageType == message.MessageTypeCompaction })
			if tt.abandons {
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, -1, idx)
				require.Equal(t, leafID, sess.LeafMessageID)
				return
			}
			require.ErrorContains(t, err, summaryFailedTitle)
			require.GreaterOrEqual(t, idx, 0)
			placeholder := msgs[idx]
			require.Equal(t, placeholder.ID, sess.LeafMessageID)
			require.Equal(t, "Thinking.", placeholder.ReasoningContent().Thinking)
			require.Equal(t, "sig", placeholder.ReasoningContent().Signature)
			require.Equal(t, "Partial summary.", placeholder.Content().Text)
			finish := placeholder.FinishPart()
			require.NotNil(t, finish)
			require.Equal(t, message.FinishReasonError, finish.Reason)
			require.Equal(t, "Summary failed, so nothing was compacted", finish.Message)
			require.Equal(t, tt.wantErr.Error(), finish.Details)
		})
	}
}

func TestASummaryTooLargeForTheModelSaysWhatHelps(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	tooLarge := &fantasy.ProviderError{Title: "bad request", Message: "prompt is too long", StatusCode: http.StatusBadRequest, ContextTooLargeErr: true}
	model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
		return []fantasy.StreamPart{{Type: fantasy.StreamPartTypeError, Error: tooLarge}}, nil
	}}
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	sessionID, _ := sessionWithUserMessage(t, env)

	err := a.summarizeOwned(t.Context(), sessionID, nil)
	require.ErrorIs(t, err, tooLarge)
	require.ErrorContains(t, err, summaryTooLargeHint)

	sess, err := env.sessions.Get(t.Context(), sessionID)
	require.NoError(t, err)
	leaf, err := env.messages.Get(t.Context(), sess.LeafMessageID)
	require.NoError(t, err)
	require.Equal(t, message.MessageTypeCompaction, leaf.MessageType)
	require.Equal(t, summaryFailedTitle, leaf.FinishPart().Message)
	require.Contains(t, leaf.FinishPart().Details, summaryTooLargeHint)
	require.Contains(t, leaf.FinishPart().Details, tooLarge.Error())
}

func TestAFailedSummarysTextDoesntShortenTheNextCut(t *testing.T) {
	t.Parallel()
	text := func(id string, role message.MessageRole, tokens int) message.Message {
		return message.Message{ID: id, Role: role, Parts: []message.ContentPart{message.TextContent{Text: strings.Repeat("x", tokens*4)}}}
	}
	failed := text("failed", message.Assistant, 30000)
	failed.MessageType = message.MessageTypeCompaction
	path := []message.Message{text("u1", message.User, 100), text("a1", message.Assistant, 100), text("u2", message.User, 100), failed, text("u3", message.User, 100)}
	m := Model{Model: &recordingModel{}, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(testEnv(t), m, m, "", config.ProviderConfig{})

	cut := a.cutForCompaction(session.Session{PromptTokens: 1}, path, path)

	require.Equal(t, "u1", cut.firstKeptEntryID)
}

// TestSummarizeIgnoresUnsignedReasoning covers reasoning that ends without
// an Anthropic signature: metadata under the Anthropic key that isn't
// reasoning metadata, and reasoning metadata with an empty signature. The
// stream sends no reasoning text and then fails, so the placeholder keeps
// what streamed and a stray signature would show up as a reasoning part.
func TestSummarizeIgnoresUnsignedReasoning(t *testing.T) {
	t.Parallel()
	badRequest := &fantasy.ProviderError{Title: "bad request", Message: "nope", StatusCode: http.StatusBadRequest}
	tests := map[string]fantasy.ProviderOptionsData{
		"other metadata type": &anthropic.ProviderCacheControlOptions{},
		"empty signature":     &anthropic.ReasoningOptionMetadata{},
	}
	for name, metadata := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeReasoningStart, ID: "r"},
					{Type: fantasy.StreamPartTypeReasoningEnd, ID: "r", ProviderMetadata: fantasy.ProviderMetadata{anthropic.Name: metadata}},
					{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
					{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "Partial summary."},
					{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
					{Type: fantasy.StreamPartTypeError, Error: badRequest},
				}, nil
			}}
			m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
			a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
			sessionID, _ := sessionWithUserMessage(t, env)

			require.ErrorIs(t, a.Summarize(t.Context(), sessionID, nil), badRequest)

			msgs, err := env.messages.List(t.Context(), sessionID)
			require.NoError(t, err)
			idx := slices.IndexFunc(msgs, func(m message.Message) bool { return m.MessageType == message.MessageTypeCompaction })
			require.GreaterOrEqual(t, idx, 0)
			placeholder := msgs[idx]
			require.Equal(t, "Partial summary.", placeholder.Content().Text)
			require.False(t, slices.ContainsFunc(placeholder.Parts, func(p message.ContentPart) bool {
				_, ok := p.(message.ReasoningContent)
				return ok
			}))
		})
	}
}

func TestSummarizeAsksForAnOutputLimit(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		model Model
		want  *int64
	}{
		"a model limit above the summary cap": {
			model: Model{CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 128000}},
			want:  new(int64(15_750)),
		},
		"the model's own limit at the cap": {
			model: Model{CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 15_750}},
			want:  new(int64(15_750)),
		},
		"a configured max below the cap": {
			model: Model{
				CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 128000},
				ModelCfg:   config.SelectedModel{MaxTokens: 8000},
			},
			want: new(int64(8000)),
		},
		"no known limit sends none": {
			model: Model{CatwalkCfg: catwalk.Model{ContextWindow: 200000}},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
					{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "Summary."},
					{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
					{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop},
				}, nil
			}}
			m := tt.model
			m.Model = model
			a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
			sessionID, _ := sessionWithUserMessage(t, env)

			require.NoError(t, a.Summarize(t.Context(), sessionID, nil))

			calls := model.recorded()
			require.Len(t, calls, 1)
			require.Equal(t, tt.want, calls[0].MaxOutputTokens)
		})
	}
}

func TestSummarizeWarnsWhenItStopsAtItsLimit(t *testing.T) {
	tests := map[string]struct {
		finish fantasy.FinishReason
		warns  bool
	}{
		"stopped at the limit": {finish: fantasy.FinishReasonLength, warns: true},
		"finished":             {finish: fantasy.FinishReasonStop},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			env := testEnv(t)
			model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
				return []fantasy.StreamPart{
					{Type: fantasy.StreamPartTypeTextStart, ID: "t"},
					{Type: fantasy.StreamPartTypeTextDelta, ID: "t", Delta: "Summary."},
					{Type: fantasy.StreamPartTypeTextEnd, ID: "t"},
					{Type: fantasy.StreamPartTypeFinish, FinishReason: tt.finish},
				}, nil
			}}
			m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
			a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
			sessionID, _ := sessionWithUserMessage(t, env)

			require.NoError(t, a.Summarize(t.Context(), sessionID, nil))

			require.Equal(t, tt.warns, strings.Contains(logs.String(), "Compaction summary stopped at its output limit"), logs.String())
		})
	}
}

// TestSummarizeFailsWithoutSummaryText covers a summary whose thinking used
// its whole output limit: the session goes back to where it was, so its
// history stays and a retry can summarize it.
func TestSummarizeFailsWithoutSummaryText(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	model := &recordingModel{respond: func(int) ([]fantasy.StreamPart, error) {
		return []fantasy.StreamPart{
			{Type: fantasy.StreamPartTypeReasoningStart, ID: "r"},
			{Type: fantasy.StreamPartTypeReasoningDelta, ID: "r", Delta: "Thinking."},
			{Type: fantasy.StreamPartTypeReasoningEnd, ID: "r"},
			{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonLength},
		}, nil
	}}
	m := Model{Model: model, CatwalkCfg: catwalk.Model{ContextWindow: 200000, DefaultMaxTokens: 1000}}
	a := sideCallAgent(env, m, m, "", config.ProviderConfig{})
	sessionID, leafID := sessionWithUserMessage(t, env)

	require.ErrorIs(t, a.Summarize(t.Context(), sessionID, nil), errEmptySummary)

	sess, err := env.sessions.Get(t.Context(), sessionID)
	require.NoError(t, err)
	require.Equal(t, leafID, sess.LeafMessageID)
	msgs, err := env.messages.List(t.Context(), sessionID)
	require.NoError(t, err)
	require.False(t, slices.ContainsFunc(msgs, func(m message.Message) bool { return m.MessageType == message.MessageTypeCompaction }))
}
