package apiserver_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAPresenceReportCountsAsClientInput(t *testing.T) {
	h := start(t, false)
	before := time.Now()

	_, err := h.client("tui").Call(t.Context(), "client.presence", map[string]any{"session_id": "s1", "open": true}, nil)
	require.NoError(t, err)

	require.False(t, h.s.LastInput().Before(before))
}

func TestAMutatingCallCountsAsClientInput(t *testing.T) {
	h := start(t, false)
	before := time.Now()

	createSession(t, h.client("tui"))

	require.False(t, h.s.LastInput().Before(before))
}

func TestAReadIsNotClientInput(t *testing.T) {
	h := start(t, false)

	_, err := h.client("tui").Call(t.Context(), "instance.get", nil, nil)
	require.NoError(t, err)

	require.True(t, h.s.LastInput().IsZero())
}
