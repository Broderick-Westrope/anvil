package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

// method is one call of the contract.
type method struct {
	fn func(ctx context.Context, call *callContext, params json.RawMessage) (any, error)
	// agentAllowed lets agent processes call it (see classifyConn).
	agentAllowed bool
	// mutates marks calls whose results are kept by idempotency key.
	mutates       bool
	editorAllowed bool
}

// callContext is what a method knows about its call.
type callContext struct {
	client string
	caller caller
}

// handle adapts a typed method. An empty body decodes as P's zero value.
func handle[P, R any](fn func(context.Context, *callContext, P) (R, error)) func(context.Context, *callContext, json.RawMessage) (any, error) {
	return func(ctx context.Context, call *callContext, raw json.RawMessage) (any, error) {
		var params P
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &params); err != nil {
				return nil, &api.Error{Reason: api.ReasonBadRequest, Message: err.Error()}
			}
		}
		return fn(ctx, call, params)
	}
}

type (
	sessionRef struct {
		SessionID string `json:"session_id"`
	}
	sessionListParams struct {
		WorkingDir string `json:"working_dir"`
		All        bool   `json:"all"`
	}
	sessionCreateParams struct {
		Title string `json:"title"`
	}
	turnSubmitParams struct {
		SessionID string          `json:"session_id"`
		Prompt    string          `json:"prompt"`
		Input     api.QueuedInput `json:"input"`
	}
	permissionAnswerParams struct {
		ID string `json:"id"`
		// Decision is allow_once, allow_session, allow_forever or deny.
		Decision    string `json:"decision"`
		Reason      string `json:"reason"`
		ToolPattern string `json:"tool_pattern"`
		// InputPatterns are the rule's patterns, one rule each, as the
		// permission dialog splits them; none is one rule for any input.
		InputPatterns []string `json:"input_patterns"`
		// Scope is global or workspace, for allow_forever.
		Scope string `json:"scope"`
	}
	modesSetParams struct {
		YoloLevel *int    `json:"yolo_level"`
		Bouncer   *string `json:"bouncer"`
	}
	scopeParams struct {
		Scopes []string `json:"scopes"`
	}
	empty struct{}

	textResult struct {
		Text string `json:"text"`
	}
)

func (s *Server) registerMethods() map[string]method {
	read := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, agentAllowed: true}
	}
	return map[string]method{
		"session.list":   read(handle(s.sessionList)),
		"session.get":    read(handle(s.sessionGet)),
		"message.list":   read(handle(s.messageList)),
		"queue.get":      read(handle(s.queueGet)),
		"modes.get":      read(handle(s.modesGet)),
		"permission.get": read(handle(s.permissionGet)),
		"events.scope":   read(handle(s.eventsScope)),
		"client.ping":    read(handle(func(context.Context, *callContext, empty) (empty, error) { return empty{}, nil })),
		"client.count": read(handle(func(context.Context, *callContext, empty) (api.ClientCount, error) {
			return api.ClientCount{Clients: s.Clients()}, nil
		})),

		"session.create": {fn: handle(s.sessionCreate), agentAllowed: true, mutates: true},
		"turn.submit":    {fn: handle(s.turnSubmit), agentAllowed: true, mutates: true},
		"turn.cancel":    {fn: handle(s.turnCancel), agentAllowed: true, mutates: true},

		"permission.answer": {fn: handle(s.permissionAnswer), mutates: true},
		"modes.set":         {fn: handle(s.modesSet), mutates: true},
		"client.presence":   {fn: handle(s.clientPresence)},

		"permission.unresolved_count": read(handle(s.permissionUnresolvedCount)),
	}
}

func (s *Server) sessionList(ctx context.Context, _ *callContext, p sessionListParams) ([]api.Session, error) {
	dir := p.WorkingDir
	if dir == "" && !p.All {
		dir = s.ws.WorkingDir()
	}
	sessions, err := s.ws.ListSessions(ctx, dir)
	if err != nil {
		return nil, err
	}
	out := make([]api.Session, 0, len(sessions))
	for _, sess := range sessions {
		out = append(out, apiconv.Session(sess))
	}
	return out, nil
}

func (s *Server) sessionGet(ctx context.Context, _ *callContext, p sessionRef) (api.Session, error) {
	sess, err := s.ws.GetSession(ctx, p.SessionID)
	if err != nil {
		return api.Session{}, err
	}
	return apiconv.Session(sess), nil
}

func (s *Server) messageList(ctx context.Context, _ *callContext, p sessionRef) (api.Messages, error) {
	// Flush first, then read the head, then the database: every message
	// event after the head is newer than what the read returns.
	if err := s.app.Messages.FlushAll(ctx); err != nil {
		return api.Messages{}, err
	}
	head := s.j.Head()
	msgs, err := s.app.Messages.List(ctx, p.SessionID)
	if err != nil {
		return api.Messages{}, err
	}
	wire, err := apiconv.Messages(msgs)
	if err != nil {
		return api.Messages{}, err
	}
	return api.Messages{Messages: wire, Seq: s.j.Cursor(head)}, nil
}

func (s *Server) queueGet(_ context.Context, _ *callContext, p sessionRef) (api.Queue, error) {
	return s.queue(p.SessionID), nil
}

func (s *Server) queue(sessionID string) api.Queue {
	return api.Queue{
		SessionID: sessionID,
		Paused:    s.ws.AgentQueuePaused(sessionID),
		Items:     apiconv.QueuedItems(s.ws.AgentQueuedItems(sessionID)),
	}
}

func (s *Server) modesGet(context.Context, *callContext, empty) (api.Modes, error) {
	return s.modes(), nil
}

func (s *Server) modes() api.Modes {
	level := s.ws.PermissionYoloLevel()
	return api.Modes{
		Yolo: level.String(), YoloLevel: int(level),
		Bouncer: string(s.ws.PermissionBouncerMode()), BouncerConfigured: s.ws.PermissionBouncerConfigured(),
	}
}

func (s *Server) permissionGet(context.Context, *callContext, empty) (*api.PermissionRequest, error) {
	return s.pendingPermission(), nil
}

func (s *Server) pendingPermission() *api.PermissionRequest {
	waiting := s.prompts.waitingPrompts()
	if len(waiting) == 0 {
		return nil
	}
	return &waiting[0]
}

func (s *Server) eventsScope(_ context.Context, call *callContext, p scopeParams) (empty, error) {
	if !s.clients.setScopes(call.client, p.Scopes) {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: "client " + call.client + " has no open event stream"}
	}
	return empty{}, nil
}

func (s *Server) sessionCreate(ctx context.Context, call *callContext, p sessionCreateParams) (api.Session, error) {
	sess, err := s.ws.CreateSession(ctx, p.Title)
	if err != nil {
		return api.Session{}, err
	}
	s.creators.set(sess.ID, call.client)
	return apiconv.Session(sess), nil
}

// ownSession refuses an agent's call on a session its client didn't
// create, so an agent can't borrow another session's permissions.
func (s *Server) ownSession(call *callContext, sessionID string) error {
	if !call.caller.agent || (call.client != "" && s.creators.get(sessionID) == call.client) {
		return nil
	}
	return &api.Error{Reason: api.ReasonForbidden, Message: "agent processes may only drive sessions their own client created"}
}

func (s *Server) turnSubmit(ctx context.Context, call *callContext, p turnSubmitParams) (api.TurnTicket, error) {
	if err := s.ownSession(call, p.SessionID); err != nil {
		return api.TurnTicket{}, err
	}
	return s.turns.submit(ctx, p.SessionID, p.Prompt, apiconv.FromQueuedInput(p.Input))
}

func (s *Server) turnCancel(_ context.Context, call *callContext, p sessionRef) (empty, error) {
	if err := s.ownSession(call, p.SessionID); err != nil {
		return empty{}, err
	}
	s.ws.AgentCancel(p.SessionID)
	return empty{}, nil
}

var decisions = map[string]bool{"allow_once": true, "allow_session": true, "allow_forever": true, "deny": true}

// confirmDecisions are the answers a confirm prompt takes, since no grant
// can lift its rule.
var confirmDecisions = map[string]struct{}{"allow_once": {}, "deny": {}}

func (s *Server) permissionAnswer(_ context.Context, call *callContext, p permissionAnswerParams) (api.PermissionAnswerResult, error) {
	if !decisions[p.Decision] {
		return api.PermissionAnswerResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: fmt.Sprintf("unknown decision %q", p.Decision)}
	}
	answerer, ok := s.app.Permissions.(permission.Answerer)
	if !ok {
		return api.PermissionAnswerResult{}, &api.Error{Reason: api.ReasonNotImplemented, Message: "permission service can't take answers"}
	}
	waiting := s.ws.PermissionsPending()
	i := slices.IndexFunc(waiting, func(w permission.PendingPermission) bool { return w.ID == p.ID })
	if i < 0 {
		return api.PermissionAnswerResult{}, &api.Error{Reason: api.ReasonAlreadyResolved, Message: "the prompt is no longer pending"}
	}
	_, takes := confirmDecisions[p.Decision]
	if waiting[i].ConfirmRule != "" && !takes {
		return api.PermissionAnswerResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: "a confirm prompt takes only allow_once or deny"}
	}
	var res api.PermissionAnswerResult
	if grant := s.ruleGrant(waiting[i].SessionID, p); grant != nil {
		var ruleErr error
		for _, pattern := range inputPatterns(p) {
			if err := grant(pattern); err != nil && ruleErr == nil {
				ruleErr = err
			}
		}
		if ruleErr != nil {
			res.RuleError = ruleErr.Error()
		}
	}
	if !answerer.Answer(p.ID, call.client, p.Decision != "deny", p.Reason) {
		return api.PermissionAnswerResult{}, &api.Error{Reason: api.ReasonAlreadyResolved, Message: "another client answered first"}
	}
	return res, nil
}

// ruleGrant returns what writes the answer's rule. Rules are written
// before answering, as the TUI does, so the requester's retry sees them;
// a losing answer may still have added one, the same outcome as the TUI's
// grant racing a cancel.
func (s *Server) ruleGrant(sessionID string, p permissionAnswerParams) func(string) error {
	switch p.Decision {
	case "allow_session":
		return func(pattern string) error {
			return s.ws.PermissionGrantSession(sessionID, p.ToolPattern, pattern, config.PermissionAllow)
		}
	case "allow_forever":
		scope := config.ScopeGlobal
		if p.Scope == "workspace" {
			scope = config.ScopeWorkspace
		}
		return func(pattern string) error {
			return s.ws.PermissionGrantForever(p.ToolPattern, pattern, config.PermissionAllow, scope)
		}
	}
	return nil
}

// inputPatterns returns the rule's patterns; with none, one empty pattern,
// which the permission service reads as any input.
func inputPatterns(p permissionAnswerParams) []string {
	if len(p.InputPatterns) == 0 {
		return []string{""}
	}
	return p.InputPatterns
}

func (s *Server) modesSet(_ context.Context, _ *callContext, p modesSetParams) (api.Modes, error) {
	if p.YoloLevel != nil {
		s.ws.PermissionSetYoloLevel(config.YoloLevel(*p.YoloLevel))
	}
	if p.Bouncer != nil {
		s.ws.PermissionSetBouncerMode(permission.BouncerMode(*p.Bouncer))
	}
	return s.modes(), nil
}

// creators remembers which client created each session through the
// contract, for ownSession. It lives as long as the server.
type creators struct {
	mu sync.Mutex
	by map[string]string
}

func (c *creators) set(sessionID, client string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[string]string{}
	}
	c.by[sessionID] = client
}

func (c *creators) get(sessionID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.by[sessionID]
}

type (
	sinceParams struct {
		// Since is Unix ms; 0 counts from the start.
		Since int64 `json:"since"`
	}
	countResult struct {
		Count int `json:"count"`
	}
)

func (s *Server) permissionUnresolvedCount(ctx context.Context, _ *callContext, p sinceParams) (countResult, error) {
	n, err := s.ws.PermissionUnresolvedCount(ctx, apiconv.FromUnixMillis(p.Since))
	if err != nil {
		return countResult{}, err
	}
	return countResult{Count: n}, nil
}
