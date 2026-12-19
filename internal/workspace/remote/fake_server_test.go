package remote_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

// logs records every log line the tests' workspaces write, so a test can
// check what a failure it caused reported.
var logs = &logRecorder{}

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(logs))
	os.Exit(m.Run())
}

type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (r *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec.Clone())
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }

func (r *logRecorder) WithGroup(string) slog.Handler { return r }

var uniqueSeq atomic.Int64

// unique returns a value no other test, or other run of this one, uses.
func unique(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("%s#%d", t.Name(), uniqueSeq.Add(1))
}

// warnings returns the messages of the warnings logged with key set to
// value; tests pass a value unique to them, as they run in parallel.
func warnings(key, value string) []string {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	var out []string
	for _, rec := range logs.records {
		if rec.Level != slog.LevelWarn {
			continue
		}
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == key && a.Value.String() == value {
				out = append(out, rec.Message)
				return false
			}
			return true
		})
	}
	return out
}

type recordedCall struct {
	method string
	params map[string]any
}

// fakeServer speaks the anvil serve contract over a Unix socket with
// canned results, standing in for the serving process.
type fakeServer struct {
	socket string

	mu      sync.Mutex
	info    api.Info
	results map[string]any
	errs    map[string]*api.Error
	seqs    map[string]string
	after   map[string]func()
	stalled map[string]bool
	delays  map[string]time.Duration
	calls   []recordedCall
	events  []api.Event
	drops   int
	changed chan struct{}
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	dir, err := os.MkdirTemp("", "remote")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeServer{
		socket:  filepath.Join(dir, "s.sock"),
		info:    api.Info{Protocol: api.Protocol},
		results: map[string]any{},
		errs:    map[string]*api.Error{},
		seqs:    map[string]string{},
		after:   map[string]func(){},
		delays:  map[string]time.Duration{},
		changed: make(chan struct{}),
	}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", f.socket)
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", f.serveInfo)
	mux.HandleFunc("POST /v1/call/{method}", f.serveCall)
	mux.HandleFunc("GET /v1/events", f.serveEvents)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return f
}

// result makes method answer v.
func (f *fakeServer) result(method string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[method] = v
}

// fail makes method answer an error.
func (f *fakeServer) fail(method, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[method] = &api.Error{Reason: api.ReasonInternal, Message: message}
}

// heal makes method answer without an error again.
func (f *fakeServer) heal(method string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.errs, method)
}

// stall makes calls to method hang until the caller gives up.
func (f *fakeServer) stall(method string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stalled == nil {
		f.stalled = map[string]bool{}
	}
	f.stalled[method] = true
}

// delay makes method answer only after d, as a slow server does.
func (f *fakeServer) delay(method string, d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delays[method] = d
}

// respondAt makes method answer with cursor seq, and run after once it has
// answered, as a server whose events reach the stream late.
func (f *fakeServer) respondAt(method, seq string, after func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seqs[method] = seq
	f.after[method] = after
}

// publish appends events to the stream, numbering them in order.
func (f *fakeServer) publish(t *testing.T, scope, typ string, data any) {
	t.Helper()
	f.mu.Lock()
	seq := fmt.Sprintf("e.%d", len(f.events)+1)
	f.mu.Unlock()
	f.publishAt(t, seq, scope, typ, data)
}

// publishAt appends an event with cursor seq, as a replacement host's
// journal numbers its own events from a new epoch.
func (f *fakeServer) publishAt(t *testing.T, seq, scope, typ string, data any) {
	t.Helper()
	raw, err := json.Marshal(data)
	require.NoError(t, err)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, api.Event{Seq: seq, Type: typ, Class: api.ClassOrdered, Scope: scope, Data: raw})
	f.notifyLocked()
}

// dropStreams ends every open event stream, as a restarting network does.
func (f *fakeServer) dropStreams() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drops++
	f.notifyLocked()
}

func (f *fakeServer) notifyLocked() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// callsTo returns the params of every call to method so far.
func (f *fakeServer) callsTo(method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c.params)
		}
	}
	return out
}

func (f *fakeServer) serveInfo(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	info := f.info
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(info)
}

func (f *fakeServer) serveCall(w http.ResponseWriter, r *http.Request) {
	method := r.PathValue("method")
	var params map[string]any
	_ = json.NewDecoder(r.Body).Decode(&params)
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{method: method, params: params})
	resp := api.CallResponse{Error: f.errs[method]}
	if len(f.events) > 0 {
		resp.Seq = fmt.Sprintf("e.%d", len(f.events))
	}
	if seq, ok := f.seqs[method]; ok {
		resp.Seq = seq
	}
	if v, ok := f.results[method]; ok && resp.Error == nil {
		resp.Result, _ = json.Marshal(v)
	}
	after := f.after[method]
	stalled := f.stalled[method]
	delay := f.delays[method]
	f.mu.Unlock()
	if stalled {
		<-r.Context().Done()
		return
	}
	select {
	case <-time.After(delay):
	case <-r.Context().Done():
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
	if after != nil {
		go after()
	}
}

func (f *fakeServer) serveEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher := w.(http.Flusher)
	// Read before the first flush: a test that drops streams as soon as
	// the client sees the snapshot must end this stream too.
	f.mu.Lock()
	drops := f.drops
	f.mu.Unlock()
	next := 0
	if since := r.URL.Query().Get(api.QuerySince); since != "" {
		_, _ = fmt.Sscanf(since[strings.LastIndex(since, ".")+1:], "%d", &next)
		writeEvent(w, api.Event{Seq: since, Type: api.EventResumed, Class: api.ClassOrdered})
	} else {
		writeEvent(w, api.Event{Seq: "e.0", Type: api.EventSnapshot, Data: json.RawMessage(`{"scopes":{}}`)})
	}
	flusher.Flush()
	for {
		f.mu.Lock()
		pending := f.events[next:]
		next = len(f.events)
		changed := f.changed
		dropped := f.drops != drops
		f.mu.Unlock()
		if dropped {
			return
		}
		for _, ev := range pending {
			writeEvent(w, ev)
		}
		flusher.Flush()
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}

func writeEvent(w http.ResponseWriter, ev api.Event) {
	raw, _ := json.Marshal(ev)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
}

func remoteAttach(t *testing.T, f *fakeServer) (*remote.Workspace, error) {
	t.Helper()
	return remote.Attach(t.Context(), apiclient.New(f.socket, "tui"), nil)
}

func attach(t *testing.T, f *fakeServer) *remote.Workspace {
	t.Helper()
	w, err := remoteAttach(t, f)
	require.NoError(t, err)
	return w
}

func sessionCall() session.SubagentCall {
	return session.SubagentCall{SessionID: "child", State: session.SubagentCallRunning}
}

// stream runs w's event stream until the test ends, collecting the TUI
// messages it sends. It returns once the stream has sent its first message:
// until Stream runs, a call doesn't wait for its effects, so settle wouldn't.
func stream(t *testing.T, w *remote.Workspace) <-chan tea.Msg {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	msgs := make(chan tea.Msg, 1024)
	done := make(chan error, 1)
	started := make(chan struct{})
	var once sync.Once
	go func() {
		done <- w.Stream(ctx, func(m tea.Msg) {
			msgs <- m
			once.Do(func() { close(started) })
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(time.Second):
			t.Error("Stream didn't return after its context ended")
		}
	})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never sent a message")
	}
	return msgs
}

// settle waits until w has applied every event published so far: a call
// returns once the stream has caught up with the call's cursor.
func settle(t *testing.T, w *remote.Workspace) {
	t.Helper()
	require.NoError(t, w.RenameSession(t.Context(), "settle", "", false))
}

// drainQuiet is how long drain waits for another message before it calls
// the stream quiet.
const drainQuiet = 100 * time.Millisecond

// drain returns the messages sent so far. The stream marks an event applied
// before it hands the TUI its messages, so a call that waited for the event
// (settle) can return a moment before they arrive; drain waits until none
// has come for drainQuiet.
func drain(msgs <-chan tea.Msg) []tea.Msg {
	var out []tea.Msg
	for {
		select {
		case m := <-msgs:
			out = append(out, m)
		case <-time.After(drainQuiet):
			return out
		}
	}
}
