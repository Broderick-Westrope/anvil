package apiserver_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

// snapshotOf opens a stream on scope and returns its snapshot of it.
func snapshotOf(t *testing.T, h *harness, scope string) api.ScopeSnapshot {
	t.Helper()
	events := stream(t, h.client("snap"), []string{scope}, "")
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })
	var snap api.Snapshot
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &snap))
	return snap.Scopes[scope]
}

func parentOf(t *testing.T, h *harness, child string) string {
	t.Helper()
	var parent string
	require.NoError(t, h.f.Conn.QueryRowContext(t.Context(), "SELECT parent_session_id FROM sessions WHERE id = ?", child).Scan(&parent))
	return parent
}

// steeredChild runs a subagent and has client send it a steer.
func steeredChild(t *testing.T, h *harness, client, text string) (child, parent string) {
	t.Helper()
	child = runningChild(t, h, attachLive(t, h))
	parent = parentOf(t, h, child)
	steer(t, h, client, child, text)
	return child, parent
}

func steer(t *testing.T, h *harness, client, child, text string) {
	t.Helper()
	_, err := h.client(client).Call(t.Context(), "subagent.steer", map[string]any{"child_session_id": child, "text": text}, nil)
	require.NoError(t, err)
}

func cancelChild(t *testing.T, h *harness, child string) {
	t.Helper()
	_, err := h.client("gui").Call(t.Context(), "subagent.cancel", map[string]any{"child_session_id": child}, nil)
	require.NoError(t, err)
}

func returnedTo(snap api.ScopeSnapshot) map[string]string {
	out := map[string]string{}
	for _, r := range snap.ReturnedSteers {
		for _, item := range r.Items {
			for _, text := range item.Steers {
				out[text] = item.Client
			}
		}
	}
	return out
}

func TestARunningCallIsInItsParentsSnapshotWithItsSteers(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithAgents("reviewer")))
	child, parent := steeredChild(t, h, "gui", "look at main")
	other := createSession(t, h.client("gui"))

	calls := snapshotOf(t, h, api.SessionScope(parent)).SubagentCalls
	require.Len(t, calls, 1)
	require.Equal(t, child, calls[0].SessionID)
	require.Equal(t, parent, calls[0].ParentID)
	require.Equal(t, "running", calls[0].State)
	require.Len(t, calls[0].PendingSteers, 1)
	require.Equal(t, "look at main", calls[0].PendingSteers[0].Text)
	require.Len(t, snapshotOf(t, h, api.ScopeSessionPrefix+"*").SubagentCalls, 1)
	require.Empty(t, snapshotOf(t, h, api.SessionScope(other.ID)).SubagentCalls, "another session's snapshot leaves the call out")
}

func TestSteersACancelledChildNeverReadGoBackToTheirClient(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithAgents("reviewer")))
	child, parent := steeredChild(t, h, "gui", "look at main")
	other := createSession(t, h.client("gui"))
	events := stream(t, h.client("watch"), []string{api.SessionScope(parent)}, "")

	cancelChild(t, h, child)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventSteersReturned })
	var announced api.SteersReturned
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &announced))
	require.Equal(t, []string{"look at main"}, announced.Steers)
	require.Equal(t, "gui", announced.Client)
	got = until(t, events, func(ev api.Event) bool {
		if ev.Type != api.EventReturnedSteersChanged {
			return false
		}
		var r api.ReturnedSteers
		require.NoError(t, json.Unmarshal(ev.Data, &r))
		return len(r.Items) > 0
	})
	var returned api.ReturnedSteers
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &returned))
	require.Equal(t, parent, returned.RootSessionID)
	require.Len(t, returned.Items, 1)
	item := returned.Items[0]
	require.Equal(t, "gui", item.Client, "a client that is still calling keeps its steers")
	require.Equal(t, []string{"look at main"}, item.Steers)
	require.Equal(t, map[string]string{"look at main": "gui"}, returnedTo(snapshotOf(t, h, api.SessionScope(parent))))
	require.Empty(t, snapshotOf(t, h, api.SessionScope(other.ID)).ReturnedSteers)

	ack := func(client string, ids []string) []api.SteersReturned {
		var taken []api.SteersReturned
		_, err := h.client(client).Call(t.Context(), "steers.ack", map[string]any{"root_session_id": parent, "ids": ids}, &taken)
		require.NoError(t, err)
		return taken
	}
	require.Empty(t, ack("gui", nil))
	require.Empty(t, ack("gui", []string{"other"}))
	require.Empty(t, ack("phone", []string{item.ID}), "only the client that sent them takes them")
	taken := ack("gui", []string{item.ID})
	require.Len(t, taken, 1)
	require.Equal(t, item.ID, taken[0].ID)
	require.Empty(t, snapshotOf(t, h, api.ScopeSessionPrefix+"*").ReturnedSteers)
}

func TestAQuietClientsReturnedSteersGoToTheWindow(t *testing.T) {
	h := serve(t, branchfixture.New(t, branchfixture.WithAgents("reviewer")))
	// The janitor would forget a quiet client, which also releases its
	// steers; keep it away so only the quiet check decides.
	apiserver.SetQuiet(h.s, 300*time.Millisecond, time.Hour)
	child, _ := steeredChild(t, h, "gui", "from the gui")
	streaming := h.client("streaming")
	stream(t, streaming, []string{api.ScopeGlobal}, "")
	steer(t, h, "streaming", child, "from a stream")

	cancelChild(t, h, child)

	require.Eventually(t, func() bool {
		h.s.Poke()
		client, ok := returnedTo(snapshotOf(t, h, api.ScopeSessionPrefix+"*"))["from the gui"]
		return ok && client == agent.LocalClient
	}, 3*time.Second, 100*time.Millisecond, "the window takes a quiet client's steers")
	require.Equal(t, "streaming", returnedTo(snapshotOf(t, h, api.ScopeSessionPrefix+"*"))["from a stream"], "an open stream keeps a client connected")
}
