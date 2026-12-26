package apiserver_test

import (
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
	"github.com/stretchr/testify/require"
)

func appendMessage(t *testing.T, h *harness, sessionID string, role message.MessageRole, parts ...message.ContentPart) message.Message {
	t.Helper()
	msg, err := h.f.Messages.AppendToLeaf(h.f.Context, sessionID, message.CreateMessageParams{Role: role, Parts: parts})
	require.NoError(t, err)
	return msg
}

// toolOutput is the content of m's only tool result.
func toolOutput(t *testing.T, m api.Message) string {
	t.Helper()
	msg, err := apiconv.FromMessage(m)
	require.NoError(t, err)
	results := msg.ToolResults()
	require.Len(t, results, 1)
	return results[0].Content
}

func TestMessageGetReturnsOneMessageWhole(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	sess := createSession(t, c)
	long := strings.Repeat("x", 10000)
	stored := appendMessage(t, h, sess.ID, message.Tool, message.ToolResult{ToolCallID: "c1", Name: "bash", Content: long})

	var got api.Message
	_, err := c.Call(t.Context(), "message.get", map[string]any{"id": stored.ID}, &got)

	require.NoError(t, err)
	require.Equal(t, stored.ID, got.ID)
	require.Equal(t, sess.ID, got.SessionID)
	output := toolOutput(t, got)
	require.Len(t, output, len(long))
	require.True(t, output == long, "the whole output")
}

func TestMessageGetOfAMissingMessageIsNotFound(t *testing.T) {
	h := start(t, false)

	_, err := h.client("gui").Call(t.Context(), "message.get", map[string]any{"id": "none"}, nil)

	requireReason(t, err, api.ReasonNotFound)
}
