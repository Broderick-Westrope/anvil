package apiserver_test

import (
	"encoding/json"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }

// requireReason checks err is a wire error with reason.
func requireReason(t *testing.T, err error, reason string) {
	t.Helper()
	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, reason, wire.Reason, wire.Message)
}

func branchfixtureText(text string) branchfixture.Response {
	return branchfixture.Response{Text: text, InputTokens: 10}
}

// turnID is the turn a turn.finished event ends.
func turnID(t *testing.T, ev api.Event) string {
	t.Helper()
	var fin api.TurnFinished
	require.NoError(t, json.Unmarshal(ev.Data, &fin))
	return fin.TurnID
}

// branchfixtureHeld replies with text once release is closed.
func branchfixtureHeld(text string, release <-chan struct{}) branchfixture.Response {
	return branchfixture.Response{Text: text, InputTokens: 10, Release: release}
}
