package apiserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

const (
	childSocketEnv = "ANVIL_APISERVER_TEST_CHILD_SOCKET"
	// childMethodEnv names the method the child calls, with no params,
	// instead of setting the yolo level.
	childMethodEnv = "ANVIL_APISERVER_TEST_CHILD_METHOD"
)

// TestMain lets a test re-run this binary as a child process that calls
// the server, to check how the server classifies a real peer.
func TestMain(m *testing.M) {
	if runPeerStage() {
		os.Exit(0)
	}
	if socket := os.Getenv(childSocketEnv); socket != "" {
		c := apiclient.New(socket, "child")
		method := "modes.set"
		params := map[string]any{"yolo_level": 0}
		if name := os.Getenv(childMethodEnv); name != "" {
			method = name
			params = map[string]any{}
		}
		_, err := c.Call(context.Background(), method, params, nil)
		var wire *api.Error
		if errors.As(err, &wire) {
			_, _ = os.Stdout.WriteString(wire.Reason)
		} else if err == nil {
			_, _ = os.Stdout.WriteString("ok")
		} else {
			_, _ = os.Stdout.WriteString("error: " + err.Error())
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A harness serves a branchfixture, which sets the environment with
// t.Setenv and swaps http.DefaultTransport, so a test that builds one can't
// call t.Parallel.
type harness struct {
	f       *branchfixture.Fixture
	s       *apiserver.Server
	socket  string
	chiefID string
}

func start(t *testing.T, peersAreAgents bool) *harness {
	t.Helper()
	return serveFixture(t, branchfixture.New(t), func(s *apiserver.Server) { apiserver.TreatPeersAs(s, peersAreAgents) }, "")
}

func startPeers(t *testing.T, setPeers func(*apiserver.Server)) *harness {
	t.Helper()
	return serveFixture(t, branchfixture.New(t), setPeers, "")
}

func startChief(t *testing.T) *harness {
	t.Helper()
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	return serveFixture(t, f, func(s *apiserver.Server) { apiserver.TreatPeersAs(s, false) }, chief.ID)
}

func serveFixture(t *testing.T, f *branchfixture.Fixture, setPeers func(*apiserver.Server), chiefID string) *harness {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows serves nothing yet (no named pipe), so there's no socket to test against")
	}
	s := apiserver.New(f.Context, f.Workspace, "test-build")
	setPeers(s)
	l, err := s.ListenHost(t.TempDir(), apiserver.HostOptions{Key: "k1"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.StopServing() })
	return &harness{f: f, s: s, socket: l.Endpoint.Socket, chiefID: chiefID}
}

func (h *harness) client(id string) *apiclient.Client { return apiclient.New(h.socket, id) }

// stream collects a client's events on a channel until the test ends.
func stream(t *testing.T, c *apiclient.Client, scopes []string, since string) <-chan api.Event {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ch := make(chan api.Event, 4096)
	ready := make(chan struct{})
	var once sync.Once
	go func() {
		_ = c.Events(ctx, scopes, since, func(ev api.Event) error {
			once.Do(func() { close(ready) })
			ch <- ev
			return nil
		})
		once.Do(func() { close(ready) })
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("event stream didn't open")
	}
	return ch
}

// until reads events until match returns true, returning everything read.
func until(t *testing.T, ch <-chan api.Event, match func(api.Event) bool) []api.Event {
	t.Helper()
	var got []api.Event
	deadline := time.After(15 * time.Second)
	for {
		select {
		case ev := <-ch:
			got = append(got, ev)
			if match(ev) {
				return got
			}
		case <-deadline:
			types := make([]string, 0, len(got))
			for _, ev := range got {
				types = append(types, ev.Type)
			}
			t.Fatalf("timed out; saw %v", types)
		}
	}
}

func createSession(t *testing.T, c *apiclient.Client) api.Session {
	t.Helper()
	var sess api.Session
	_, err := c.Call(t.Context(), "session.create", map[string]any{"title": "api test"}, &sess)
	require.NoError(t, err)
	return sess
}

func encodedParts(t *testing.T, m message.Message) string {
	t.Helper()
	raw, err := message.EncodeParts(m.Parts)
	require.NoError(t, err)
	return string(raw)
}

func TestStreamedReplyReconstructsByteForByte(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")

	chunks := make([]string, 12)
	for i := range chunks {
		chunks[i] = strings.Repeat("word ", 40) + "\n"
	}
	h.f.Provider.Enqueue(branchfixture.Response{Chunks: chunks, ChunkDelay: 45 * time.Millisecond, InputTokens: 10})

	var ticket api.TurnTicket
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hello"}, &ticket)
	require.NoError(t, err)
	require.Equal(t, "started", ticket.Disposition)
	require.NotEmpty(t, ticket.TurnID)

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished })

	transcript := apiclient.NewTranscript(nil)
	appendBytes, appends, snapshotBytes := 0, 0, 0
	finishedSeen := 0
	for _, ev := range got {
		refetch, err := transcript.Apply(ev)
		require.NoError(t, err)
		require.Empty(t, refetch, "every append must line up with the client's copy")
		if ev.Type == api.EventMessageAppend {
			appends++
			appendBytes += len(ev.Data)
			var a api.PartAppend
			require.NoError(t, json.Unmarshal(ev.Data, &a))
			wire, err := apiconv.Message(transcript.Messages[a.MessageID])
			require.NoError(t, err)
			raw, _ := json.Marshal(wire)
			snapshotBytes += len(raw)
		}
		if ev.Type == api.EventTurnFinished {
			finishedSeen++
			var fin api.TurnFinished
			require.NoError(t, json.Unmarshal(ev.Data, &fin))
			require.Equal(t, ticket.TurnID, fin.TurnID)
			require.Empty(t, fin.Error)
		}
	}
	require.Equal(t, 1, finishedSeen)
	require.Positive(t, appends, "a reply streamed across flushes must arrive as appends")
	t.Logf("streamed reply: %d appends, %d bytes; whole-message snapshots for the same updates: %d bytes", appends, appendBytes, snapshotBytes)

	var listed api.Messages
	_, err = c.Call(t.Context(), "message.list", map[string]any{"session_id": sess.ID}, &listed)
	require.NoError(t, err)
	msgs, err := apiconv.FromMessages(listed.Messages)
	require.NoError(t, err)
	require.NotEmpty(t, msgs)
	for _, want := range msgs {
		have, ok := transcript.Messages[want.ID]
		require.True(t, ok, "message %s missing from the stream", want.ID)
		require.Equal(t, encodedParts(t, want), encodedParts(t, have), "message %s", want.ID)
	}
}

func TestQueuedTurnGetsItsOwnFinish(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")

	started := make(chan struct{})
	release := make(chan struct{})
	h.f.Provider.Enqueue(
		branchfixture.Response{Text: "first", Started: started, Release: release},
		branchfixture.Response{Text: "second"},
	)
	var first, second api.TurnTicket
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "one"}, &first)
	require.NoError(t, err)
	<-started
	_, err = c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "two"}, &second)
	require.NoError(t, err)
	require.Equal(t, "queued", second.Disposition)
	require.NotEqual(t, first.TurnID, second.TurnID)
	close(release)

	finished := map[string]int{}
	until(t, events, func(ev api.Event) bool {
		if ev.Type == api.EventTurnFinished {
			var fin api.TurnFinished
			require.NoError(t, json.Unmarshal(ev.Data, &fin))
			finished[fin.TurnID]++
		}
		return len(finished) == 2
	})
	require.Equal(t, map[string]int{first.TurnID: 1, second.TurnID: 1}, finished)
}

func TestResumeReplaysOnlyLaterEventsAndForeignCursorsResync(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)

	cursor, err := c.Call(t.Context(), "modes.get", nil, nil)
	require.NoError(t, err)
	_, err = c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hi"}, nil)
	require.NoError(t, err)

	resumed := stream(t, h.client("tui-2"), []string{api.SessionScope(sess.ID)}, cursor)
	got := until(t, resumed, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished })
	require.Equal(t, api.EventResumed, got[0].Type)
	for _, ev := range got[1:] {
		require.Greater(t, seqOf(t, ev.Seq), seqOf(t, cursor), "a resumed stream must only replay events after its cursor")
	}

	foreign := stream(t, h.client("tui-3"), []string{api.ScopeGlobal}, "deadbeef.1")
	got = until(t, foreign, func(ev api.Event) bool { return ev.Type == api.EventSnapshot })
	require.Equal(t, api.EventResync, got[0].Type)
}

func seqOf(t *testing.T, cursor string) int {
	t.Helper()
	_, num, ok := strings.Cut(cursor, ".")
	require.True(t, ok)
	var n int
	for _, r := range num {
		n = n*10 + int(r-'0')
	}
	return n
}

// prompt opens a permission prompt directly on the service and returns
// its result once answered.
func prompt(t *testing.T, h *harness) <-chan permission.RequestResult {
	t.Helper()
	out := make(chan permission.RequestResult, 1)
	go func() {
		res, err := h.f.Permissions.Request(h.f.Context, permission.CreatePermissionRequest{
			SessionID: "s-prompt", ToolCallID: "call-1", ToolName: "bash", Action: "execute", Input: "rm -rf build", Path: "/tmp",
		})
		if err == nil {
			out <- res
		}
	}()
	return out
}

func TestPermissionFirstAnswerWinsAcrossClients(t *testing.T) {
	h := start(t, false)
	tui, gui := h.client("tui"), h.client("gui")
	tuiEvents := stream(t, tui, []string{api.ScopeGlobal}, "")
	guiEvents := stream(t, gui, []string{api.ScopeGlobal}, "")

	before := time.Now().UnixMilli()
	result := prompt(t, h)
	req := until(t, tuiEvents, func(ev api.Event) bool { return ev.Type == api.EventPermissionRequested })
	var pending api.PermissionRequest
	require.NoError(t, json.Unmarshal(req[len(req)-1].Data, &pending))
	require.Equal(t, "bash", pending.ToolName)
	require.Equal(t, "rm -rf build", pending.Input)
	require.Equal(t, "permission:"+pending.ID, req[len(req)-1].Key)
	require.GreaterOrEqual(t, pending.CreatedAt, before, "a prompt says when it was shown")
	require.LessOrEqual(t, pending.CreatedAt, time.Now().UnixMilli())

	_, err := gui.Call(t.Context(), "permission.answer", map[string]any{"id": pending.ID, "decision": "deny", "reason": "not now"}, nil)
	require.NoError(t, err)
	_, err = tui.Call(t.Context(), "permission.answer", map[string]any{"id": pending.ID, "decision": "allow_once"}, nil)
	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonAlreadyResolved, wire.Reason)

	res := <-result
	require.False(t, res.Granted)
	for _, ch := range []<-chan api.Event{tuiEvents, guiEvents} {
		got := until(t, ch, func(ev api.Event) bool { return ev.Type == api.EventPermissionResolved })
		var resolved api.PermissionResolved
		require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &resolved))
		require.Equal(t, "permission:"+pending.ID, got[len(got)-1].Key, "a person's prompt ends under its own key")
		require.Equal(t, "call-1", resolved.ToolCallID)
		require.Equal(t, pending.ID, resolved.RequestID)
		require.Equal(t, "gui", resolved.Client, "the winner is named, so a loser can say who answered")
		require.Equal(t, api.PermissionDenied, resolved.Outcome)
	}
}

func TestAgentCallersGetTheAllowList(t *testing.T) {
	h := start(t, true)
	agent := h.client("agent")

	var wire *api.Error
	_, err := agent.Call(t.Context(), "permission.answer", map[string]any{"id": "x", "decision": "allow_once"}, nil)
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonForbidden, wire.Reason)

	_, err = agent.Call(t.Context(), "modes.set", map[string]any{"yolo_level": 2}, nil)
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonForbidden, wire.Reason)

	other, err := h.f.Workspace.CreateSession(t.Context(), "someone else's")
	require.NoError(t, err)
	_, err = agent.Call(t.Context(), "turn.submit", map[string]any{"session_id": other.ID, "prompt": "borrow your yolo"}, nil)
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonForbidden, wire.Reason)

	own := createSession(t, agent)
	_, err = agent.Call(t.Context(), "turn.submit", map[string]any{"session_id": own.ID, "prompt": "fine"}, nil)
	require.NoError(t, err)
	_, err = agent.Call(t.Context(), "session.list", nil, nil)
	require.NoError(t, err)
}

func TestRealPeerThatDescendsFromAnvilIsAnAgent(t *testing.T) {
	h := startPeers(t, apiserver.InspectPeers)

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), childSocketEnv+"="+h.socket)
	out, err := cmd.Output()
	require.NoError(t, err)
	require.Equal(t, api.ReasonForbidden, string(out), "a child of the serving process must not change modes")
}

func TestSubmitRetriedWithSameKeyRunsOnce(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")

	httpc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", h.socket)
	}}}
	body, _ := json.Marshal(map[string]any{"session_id": sess.ID, "prompt": "once"})
	var tickets []api.TurnTicket
	for range 2 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://anvil/v1/call/turn.submit", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set(api.HeaderClient, "tui")
		req.Header.Set(api.HeaderIdempotencyKey, "same-key")
		resp, err := httpc.Do(req)
		require.NoError(t, err)
		var out api.CallResponse
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		_ = resp.Body.Close()
		var ticket api.TurnTicket
		require.NoError(t, json.Unmarshal(out.Result, &ticket))
		tickets = append(tickets, ticket)
	}
	require.Equal(t, tickets[0], tickets[1])
	until(t, events, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished })
	turns := 0
	for _, r := range h.f.Provider.Requests() {
		// The session's title is generated by a request of its own.
		if !strings.Contains(r.Body, "Label the following conversation") {
			turns++
		}
	}
	require.Equal(t, 1, turns, "the retry must not start a second turn")
}

func TestHoldIsReleasedWhenItsClientGoesQuiet(t *testing.T) {
	h := start(t, false)
	apiserver.SetQuiet(h.s, 300*time.Millisecond, 50*time.Millisecond)
	c := h.client("phone")
	sess := createSession(t, c)

	var held struct {
		HoldID string `json:"hold_id"`
	}
	_, err := c.Call(t.Context(), "queue.hold", map[string]any{"session_id": sess.ID}, &held)
	require.NoError(t, err)
	require.Equal(t, 1, apiserver.HoldCount(h.s))
	require.Eventually(t, func() bool { return apiserver.HoldCount(h.s) == 0 }, 5*time.Second, 50*time.Millisecond)
}

func TestAClientIsForgottenWhenItsLastStreamCloses(t *testing.T) {
	h := start(t, false)
	c := h.client("window")
	sess := createSession(t, c)
	openStream := func() (closeStream func()) {
		ctx, cancel := context.WithCancel(t.Context())
		opened := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			var once sync.Once
			_ = c.Events(ctx, []string{api.ScopeGlobal}, "", func(api.Event) error {
				once.Do(func() { close(opened) })
				return nil
			})
		}()
		<-opened
		return func() {
			cancel()
			<-done
		}
	}
	closeFirst := openStream()
	closeSecond := openStream()

	_, err := c.Call(t.Context(), "queue.hold", map[string]any{"session_id": sess.ID}, nil)
	require.NoError(t, err)
	require.Equal(t, 1, apiserver.HoldCount(h.s))

	closeFirst()
	require.Never(t, func() bool { return apiserver.HoldCount(h.s) == 0 }, 200*time.Millisecond, 10*time.Millisecond,
		"another open stream keeps the client")
	closeSecond()
	require.Eventually(t, func() bool { return apiserver.HoldCount(h.s) == 0 }, 2*time.Second, 10*time.Millisecond,
		"closing the last stream forgets the client well before the 30s quiet timeout")
}

func TestProxiedRequestsAreRefused(t *testing.T) {
	h := start(t, false)
	httpc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", h.socket)
	}}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://anvil/v1/info", nil)
	require.NoError(t, err)
	req.Header.Set("X-Forwarded-For", "100.64.0.7")
	resp, err := httpc.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

// TestRandomFlushesConvergeOnTheStoredMessage drives a message through
// random streaming, resets, tool calls and finishes, with pauses around
// the flush debounce, and checks a client applying the stream ends with
// exactly what the database holds.
func TestRandomFlushesConvergeOnTheStoredMessage(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")

	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, 2))
	ctx := h.f.Context
	var ids []string
	for m := range 3 {
		msg, err := h.f.Messages.Create(ctx, sess.ID, message.CreateMessageParams{Role: message.Assistant})
		require.NoError(t, err)
		ids = append(ids, msg.ID)
		for step := range 60 {
			switch r := rng.IntN(10); {
			case r < 6:
				msg.AppendContent(strings.Repeat("x", 1+rng.IntN(30)))
			case r < 7:
				msg.ResetStreamedContent()
				msg.AppendContent("again ")
			case r < 8:
				msg.AppendReasoningContent("thinking ")
			case r < 9:
				msg.AddToolCall(message.ToolCall{ID: "tc-" + string(rune('a'+m)) + "-" + string(rune('a'+step%26)), Name: "bash", Input: "{}"})
			default:
				msg.AppendContent("tail")
			}
			require.NoError(t, h.f.Messages.Update(ctx, msg))
			time.Sleep(time.Duration(rng.IntN(50)) * time.Millisecond)
		}
		msg.AddFinish(message.FinishReasonEndTurn, "", "")
		require.NoError(t, h.f.Messages.Update(ctx, msg))
	}
	require.NoError(t, h.f.Messages.FlushAll(ctx))
	cursor, err := c.Call(t.Context(), "modes.get", nil, nil)
	require.NoError(t, err)

	transcript := apiclient.NewTranscript(nil)
	until(t, events, func(ev api.Event) bool {
		refetch, err := transcript.Apply(ev)
		require.NoError(t, err)
		require.Empty(t, refetch)
		return ev.Type == api.EventHead && seqOf(t, ev.Seq) >= seqOf(t, cursor)
	})
	stored, err := h.f.Messages.List(ctx, sess.ID)
	require.NoError(t, err)
	require.Len(t, stored, len(ids))
	for _, want := range stored {
		require.Equal(t, encodedParts(t, want), encodedParts(t, transcript.Messages[want.ID]), "message %s", want.ID)
	}
}

func TestProviderErrorReachesTurnFinished(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")
	h.f.Provider.Enqueue(branchfixture.Response{Status: http.StatusUnauthorized}, branchfixture.Response{Status: http.StatusUnauthorized})

	var ticket api.TurnTicket
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "fail"}, &ticket)
	require.NoError(t, err)
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished })
	var fin api.TurnFinished
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &fin))
	require.Equal(t, ticket.TurnID, fin.TurnID)
	require.NotEmpty(t, fin.Error, "a failed turn must carry its error")
}

func TestCancelEndsTheTurn(t *testing.T) {
	h := start(t, false)
	c := h.client("tui")
	sess := createSession(t, c)
	events := stream(t, c, []string{api.SessionScope(sess.ID)}, "")
	started := make(chan struct{})
	h.f.Provider.Enqueue(branchfixture.Response{Text: "never", Started: started, Release: make(chan struct{})})

	var ticket api.TurnTicket
	_, err := c.Call(t.Context(), "turn.submit", map[string]any{"session_id": sess.ID, "prompt": "hang"}, &ticket)
	require.NoError(t, err)
	<-started
	_, err = c.Call(t.Context(), "turn.cancel", map[string]any{"session_id": sess.ID}, nil)
	require.NoError(t, err)
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventTurnFinished })
	var fin api.TurnFinished
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &fin))
	require.Equal(t, ticket.TurnID, fin.TurnID)
}

func TestALocalAnswerIsNamedLocal(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	result := prompt(t, h)
	req := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionRequested })
	var pending api.PermissionRequest
	require.NoError(t, json.Unmarshal(req[len(req)-1].Data, &pending))

	h.f.Permissions.Grant(permission.PermissionRequest{ID: pending.ID, ToolCallID: pending.ToolCallID})

	<-result
	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionResolved })
	var resolved api.PermissionResolved
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &resolved))
	require.Equal(t, "local", resolved.Client)
}

func TestAPromptARestartWithdrawsResolvesAsDeferred(t *testing.T) {
	h := start(t, false)
	c := h.client("gui")
	events := stream(t, c, []string{api.ScopeGlobal}, "")
	prompt(t, h)
	req := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionRequested })
	var pending api.PermissionRequest
	require.NoError(t, json.Unmarshal(req[len(req)-1].Data, &pending))

	h.f.Permissions.(permission.Deferrer).DeferPrompts()

	got := until(t, events, func(ev api.Event) bool { return ev.Type == api.EventPermissionResolved })
	var resolved api.PermissionResolved
	require.NoError(t, json.Unmarshal(got[len(got)-1].Data, &resolved))
	require.Equal(t, api.PermissionResolved{ToolCallID: "call-1", RequestID: pending.ID, Outcome: api.PermissionDeferred}, resolved)
}

func TestPresenceRecordsTheClientsHerdrTab(t *testing.T) {
	h := start(t, false)
	c := h.client("window")
	sess := createSession(t, c)

	_, err := c.Call(t.Context(), "client.presence", map[string]any{
		"session_id": sess.ID, "open": true, "herdr_tab_id": "tab-7", "herdr_pane_id": "pane-7",
	}, nil)
	require.NoError(t, err)
	require.Equal(t, "tab-7", h.f.Workspace.App().HerdrTab(sess.ID))
}
