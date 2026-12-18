// Package apiserver serves the anvil serve contract (see
// plans/completed/design-2026-12-16-serve-contract.md) for one running workspace:
// calls on POST /v1/call/{method}, the event stream on GET /v1/events, and
// GET /v1/info.
package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/journal"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

const (
	// journalBytes bounds the event ring. Streaming replies dominate it,
	// and appends keep those small.
	journalBytes = 64 << 20
	// maxCallBody bounds a call's request, which may carry attachments.
	maxCallBody = 32 << 20
)

// Server serves one workspace. Create it with New before the workspace's
// services publish anything worth recording.
type Server struct {
	noLiveState sync.Once
	ws          *workspace.AppWorkspace
	app         *app.App
	j           *journal.Journal
	rec         *recorder
	ctx         context.Context
	buildID     string
	methods     map[string]method
	clients     *clients
	idem        *idempotency
	turns       *turns
	derived     *derived
	// onStop asks the host to stop; nil in a window. ListenHost sets it
	// before serving.
	onStop   func()
	changes  *leadChanges
	creators creators
	holds    holds
	prompts  *prompts
	// liveChanged says liveSessions may have changed; capacity 1,
	// non-blocking sends.
	liveChanged chan struct{}
	// onReload restarts a host for instance.reload; nil in a window.
	// ListenHost sets it before serving.
	onReload func(ctx context.Context) error
	// updateReady is the build SetUpdateReady last published.
	updateReady atomic.Pointer[string]
	// updateFailed is the update SetUpdateFailed last published, or nil.
	updateFailed atomic.Pointer[api.UpdateFailed]
	// updateAvailable reads the newer release the instance carries.
	updateAvailable atomic.Pointer[func() (app.UpdateAvailableMsg, bool)]
	// lastInput is when a client last gave input, in Unix nanoseconds.
	lastInput atomic.Int64
	// quiet is how long a client may go without a stream, call or ping
	// before its holds are released.
	quiet time.Duration
	// classifyOverride replaces classifyConn in tests.
	classifyOverride func(net.Conn) caller
}

// New taps ws's services into a fresh journal. ctx is the instance's
// lifetime: calls run under it, not under their request's context, so a
// dropped connection never leaves a command half done.
func New(ctx context.Context, ws *workspace.AppWorkspace, buildID string) *Server {
	j := journal.New(journalBytes)
	s := &Server{
		ws:      ws,
		app:     ws.App(),
		j:       j,
		rec:     newRecorder(j),
		ctx:     ctx,
		buildID: buildID,
		clients: newClients(),
		idem:    newIdempotency(),
		quiet:   30 * time.Second,

		liveChanged: make(chan struct{}, 1),
	}
	readUpdate := s.app.UpdateAvailable
	s.updateAvailable.Store(&readUpdate)
	s.turns = newTurns(s)
	s.derived = newDerived(s)
	s.changes = newLeadChanges(s)
	s.rec.onDerived = s.derived.poke
	s.rec.onCommands = s.derived.pokeCommands
	// Config changed by the serving window's own TUI reaches clients too.
	ws.Store().OnChange(func() { s.derived.pokeConfig() })
	s.rec.onBusy = s.turns.setBusy
	s.rec.onPrompts = s.pokeLive
	s.prompts = newPrompts(s)
	s.rec.publishPrompt = s.prompts.publish
	s.rec.promptResolved = s.prompts.resolve
	s.rec.audience = s.audienceOf
	s.rec.attach(s.app)
	s.observeState()
	s.observeLiveSessions()
	s.methods = s.registerMethods()
	maps.Copy(s.methods, s.queueMethods())
	maps.Copy(s.methods, s.leadMethods())
	maps.Copy(s.methods, s.sessionMethods())
	maps.Copy(s.methods, s.subagentMethods())
	maps.Copy(s.methods, s.branchSummaryMethods())
	maps.Copy(s.methods, s.filetrackerMethods())
	maps.Copy(s.methods, s.lspMethods())
	maps.Copy(s.methods, s.mcpMethods())
	maps.Copy(s.methods, s.configMethods())
	maps.Copy(s.methods, s.entityMethods())
	maps.Copy(s.methods, s.reviewMethods())
	go s.janitor(5 * time.Second)
	go s.derived.run(derivedSweep)
	go s.prompts.run()
	return s
}

// Handler returns the HTTP handler for the contract.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", s.handleInfo)
	mux.HandleFunc("POST /v1/call/{method}", s.handleCall)
	mux.HandleFunc("GET /v1/events", s.handleEvents)
	return refuseForwarded(mux)
}

// refuseForwarded rejects requests a proxy relayed. The socket's only
// access control is its file mode and peer user, which a proxy such as
// tailscale serve would bypass on behalf of whoever reached it.
func refuseForwarded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			lower := strings.ToLower(name)
			if lower == "forwarded" || strings.HasPrefix(lower, "x-forwarded-") || strings.HasPrefix(lower, "tailscale-") {
				writeError(w, "", &api.Error{Reason: api.ReasonForbidden, Message: "proxied requests are refused"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) info() api.Info {
	return api.Info{
		Protocol: api.Protocol,
		BuildID:  s.buildID,
		Version:  version.Version,
		PID:      os.Getpid(),
		Epoch:    s.j.Epoch(),
		Head:     s.j.Cursor(s.j.Head()),
		Instance: api.Instance{WorkingDir: s.ws.WorkingDir(), ChiefSessionIDs: s.chiefSessionIDs()},
	}
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.info())
}

func (s *Server) handleCall(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("method")
	m, ok := s.methods[name]
	if !ok {
		writeError(w, s.j.Cursor(s.j.Head()), &api.Error{Reason: api.ReasonUnknownMethod, Message: "no method " + name})
		return
	}
	caller := callerOf(r)
	editorCall := caller.editor && m.editorAllowed
	if caller.agent && !m.agentAllowed && !editorCall {
		writeError(w, s.j.Cursor(s.j.Head()), &api.Error{
			Reason:  api.ReasonForbidden,
			Message: name + " needs a person; agent processes may only read, stream events, create sessions, and submit or cancel turns on sessions they created",
		})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCallBody))
	if err != nil {
		writeError(w, s.j.Cursor(s.j.Head()), &api.Error{Reason: api.ReasonBadRequest, Message: err.Error()})
		return
	}
	client := r.Header.Get(api.HeaderClient)
	if client == "" {
		client = r.URL.Query().Get(api.QueryClient)
	}
	s.clients.touch(client)
	if m.mutates {
		s.noteInput()
	}
	call := &callContext{client: client, caller: caller}

	run := func() api.CallResponse {
		result, err := m.fn(s.ctx, call, body)
		// The head after the call is the first cursor at which a reader
		// sees every effect the call published.
		resp := api.CallResponse{Seq: s.j.Cursor(s.j.Head())}
		if err != nil {
			resp.Error = apiconv.Error(err)
			return resp
		}
		raw, err := json.Marshal(result)
		if err != nil {
			resp.Error = &api.Error{Reason: api.ReasonInternal, Message: err.Error()}
			return resp
		}
		resp.Result = raw
		return resp
	}
	var resp api.CallResponse
	if key := r.Header.Get(api.HeaderIdempotencyKey); key != "" && m.mutates {
		resp = s.idem.do(client+"\x00"+key, run)
	} else {
		resp = run()
	}
	s.clients.nudge(client)
	if resp.Error != nil {
		writeError(w, resp.Seq, resp.Error)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

var reasonStatus = map[string]int{
	api.ReasonBadRequest:     http.StatusBadRequest,
	api.ReasonUnknownMethod:  http.StatusNotFound,
	api.ReasonNotFound:       http.StatusNotFound,
	api.ReasonForbidden:      http.StatusForbidden,
	api.ReasonNotImplemented: http.StatusNotImplemented,
	api.ReasonInternal:       http.StatusInternalServerError,
}

func writeError(w http.ResponseWriter, seq string, e *api.Error) {
	status, ok := reasonStatus[e.Reason]
	if !ok {
		status = http.StatusConflict
	}
	writeJSON(w, status, api.CallResponse{Error: e, Seq: seq})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil && !errors.Is(err, http.ErrHandlerTimeout) {
		slog.Debug("Failed to write api response", "error", err)
	}
}

// idempotency remembers call results by client and key, so a retry after a
// dropped connection gets the first result instead of a second effect.
type idempotency struct {
	mu      sync.Mutex
	results map[string]*idemEntry
}

type idemEntry struct {
	done chan struct{}
	resp api.CallResponse
	at   int64
}

func newIdempotency() *idempotency {
	return &idempotency{results: map[string]*idemEntry{}}
}
