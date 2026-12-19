// Package restart keeps what a restart carries across Anvil's exec: the
// resume markers of turns the drain stopped, and each session's queued
// prompts, handed-back steers and permission grants. Everything is keyed
// by the instance that wrote it, with its pid and start token, so only
// that instance (or, once it has died, its rightful successor) takes it.
package restart

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
)

const CarryFormat = 4

type Marker struct {
	ID                 int64
	Owner              jobstore.Runner
	SessionID          string
	TurnID             string
	AssistantMessageID string
	LeafMessageID      string
	CallID             string
	LastStepFinished   bool
	DueToCompact       bool
	AgentType          string
	Provider           string
	Model              string
	Wake               bool
	HarnessPrompt      bool
	UserTurn           bool
	Unwatched          bool
	ContinuesUserTurn  bool
	CloseLead          bool
	LastQuestion       int64
	DeferredCalls      []DeferredCall
	Attempts           int
	CreatedAt          time.Time
}

type DeferredCall struct {
	ToolCallID   string `json:"tool_call_id"`
	ToolName     string `json:"tool_name"`
	Input        string `json:"input"`
	HooksRan     bool   `json:"hooks_ran,omitempty"`
	HookContext  string `json:"hook_context,omitempty"`
	HookMetadata string `json:"hook_metadata,omitempty"`
}

type Prompt struct {
	ID          int64
	SessionID   string
	Prompt      string
	Text        string
	Attachments []message.Attachment
	Skills      []string
	Paused      bool
	CreatedAt   time.Time
}

type Steers struct {
	RootSessionID string   `json:"-"`
	SessionID     string   `json:"session_id"`
	Steers        []string `json:"steers"`
	Reason        string   `json:"reason"`
	Client        string   `json:"client"`
}

type Grants struct {
	SessionID   string
	AutoApprove bool
	Rules       []config.PermissionRule
}

const (
	kindPrompt = "prompt"
	kindSteers = "steers"
	kindGrants = "grants"
)

type Store struct {
	q   db.Querier
	now func() time.Time
}

func NewStore(q db.Querier) *Store {
	return &Store{q: q, now: time.Now}
}

// SaveMarker writes m, ignoring its ID, Attempts and CreatedAt.
func (s *Store) SaveMarker(ctx context.Context, m Marker) error {
	deferred, err := json.Marshal(m.DeferredCalls)
	if err != nil {
		return fmt.Errorf("encode deferred calls for session %s: %w", m.SessionID, err)
	}
	err = s.q.InsertResumeMarker(ctx, db.InsertResumeMarkerParams{
		InstanceID:         m.Owner.InstanceID,
		Pid:                int64(m.Owner.PID),
		StartToken:         m.Owner.StartToken,
		SessionID:          m.SessionID,
		TurnID:             m.TurnID,
		AssistantMessageID: m.AssistantMessageID,
		LeafMessageID:      m.LeafMessageID,
		CallID:             m.CallID,
		LastStepFinished:   flag(m.LastStepFinished),
		DueToCompact:       flag(m.DueToCompact),
		DeferredCalls:      string(deferred),
		AgentType:          m.AgentType,
		Provider:           m.Provider,
		Model:              m.Model,
		Wake:               flag(m.Wake),
		HarnessPrompt:      flag(m.HarnessPrompt),
		UserTurn:           flag(m.UserTurn),
		Unwatched:          flag(m.Unwatched),
		ContinuesUserTurn:  flag(m.ContinuesUserTurn),
		CloseLead:          flag(m.CloseLead),
		LastQuestion:       m.LastQuestion,
		CreatedAt:          s.now().UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("save resume marker for session %s: %w", m.SessionID, err)
	}
	return nil
}

// Markers lists instanceID's markers, oldest first.
func (s *Store) Markers(ctx context.Context, instanceID string) ([]Marker, error) {
	rows, err := s.q.ListResumeMarkers(ctx, instanceID)
	if err != nil {
		return nil, fmt.Errorf("list resume markers of %s: %w", instanceID, err)
	}
	markers := make([]Marker, 0, len(rows))
	for _, r := range rows {
		m, err := markerFromRow(r)
		if err != nil {
			return nil, err
		}
		markers = append(markers, m)
	}
	return markers, nil
}

// DeferredToolCallIDs lists the tool calls a restart deferred in
// sessionID, from every marker of the session, oldest first.
func (s *Store) DeferredToolCallIDs(ctx context.Context, sessionID string) ([]string, error) {
	rows, err := s.q.ListSessionResumeMarkers(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list resume markers of session %s: %w", sessionID, err)
	}
	var ids []string
	for _, r := range rows {
		m, err := markerFromRow(r)
		if err != nil {
			return nil, err
		}
		for _, call := range m.DeferredCalls {
			ids = append(ids, call.ToolCallID)
		}
	}
	return ids, nil
}

func (s *Store) CallMarker(ctx context.Context, callID string) (Marker, bool, error) {
	row, err := s.q.GetCallResumeMarker(ctx, callID)
	if errors.Is(err, sql.ErrNoRows) {
		return Marker{}, false, nil
	}
	if err != nil {
		return Marker{}, false, fmt.Errorf("get resume marker of call %s: %w", callID, err)
	}
	m, err := markerFromRow(row)
	return m, err == nil, err
}

func markerFromRow(r db.ResumeMarker) (Marker, error) {
	m := Marker{
		ID:                 r.ID,
		Owner:              jobstore.Runner{InstanceID: r.InstanceID, PID: int(r.Pid), StartToken: r.StartToken},
		SessionID:          r.SessionID,
		TurnID:             r.TurnID,
		AssistantMessageID: r.AssistantMessageID,
		LeafMessageID:      r.LeafMessageID,
		CallID:             r.CallID,
		LastStepFinished:   r.LastStepFinished != 0,
		DueToCompact:       r.DueToCompact != 0,
		AgentType:          r.AgentType,
		Provider:           r.Provider,
		Model:              r.Model,
		Wake:               r.Wake != 0,
		HarnessPrompt:      r.HarnessPrompt != 0,
		UserTurn:           r.UserTurn != 0,
		Unwatched:          r.Unwatched != 0,
		ContinuesUserTurn:  r.ContinuesUserTurn != 0,
		CloseLead:          r.CloseLead != 0,
		LastQuestion:       r.LastQuestion,
		Attempts:           int(r.Attempts),
		CreatedAt:          time.UnixMilli(r.CreatedAt),
	}
	if err := json.Unmarshal([]byte(r.DeferredCalls), &m.DeferredCalls); err != nil {
		return Marker{}, fmt.Errorf("decode deferred calls of marker %d: %w", r.ID, err)
	}
	return m, nil
}

func (s *Store) Attempt(ctx context.Context, id int64) (int, error) {
	n, err := s.q.AttemptResumeMarker(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("count resume of marker %d: %w", id, err)
	}
	return int(n), nil
}

func (s *Store) RefundAttempt(ctx context.Context, id int64) error {
	if err := s.q.RefundResumeMarkerAttempt(ctx, id); err != nil {
		return fmt.Errorf("refund resume of marker %d: %w", id, err)
	}
	return nil
}

func (s *Store) DeleteMarker(ctx context.Context, id int64) error {
	if err := s.q.DeleteResumeMarker(ctx, id); err != nil {
		return fmt.Errorf("delete resume marker %d: %w", id, err)
	}
	return nil
}

func (s *Store) HasCallMarker(ctx context.Context, callID string) (bool, error) {
	n, err := s.q.HasCallResumeMarker(ctx, callID)
	if err != nil {
		return false, fmt.Errorf("look up resume marker of call %s: %w", callID, err)
	}
	return n != 0, nil
}

// CarryPrompts writes prompts after any owner carried before, all or none.
func (s *Store) CarryPrompts(ctx context.Context, owner jobstore.Runner, prompts []Prompt) error {
	var items []carried
	for _, p := range prompts {
		payload := promptPayload{Prompt: p.Prompt, Text: p.Text, Skills: p.Skills, Paused: p.Paused}
		for _, a := range p.Attachments {
			payload.Attachments = append(payload.Attachments, attachmentPayload(a))
		}
		items = append(items, carried{sessionID: p.SessionID, item: payload})
	}
	return s.carry(ctx, owner, kindPrompt, items)
}

// Prompts lists the prompts instanceID carried, in order. Each stays
// until DeleteCarried.
func (s *Store) Prompts(ctx context.Context, instanceID string) ([]Prompt, error) {
	var prompts []Prompt
	_, err := list(ctx, s, instanceID, kindPrompt, func(p *promptPayload, r db.RestartCarry) {
		prompt := Prompt{ID: r.ID, SessionID: r.SessionID, Prompt: p.Prompt, Text: p.Text, Skills: p.Skills, Paused: p.Paused, CreatedAt: time.UnixMilli(r.CreatedAt)}
		for _, a := range p.Attachments {
			prompt.Attachments = append(prompt.Attachments, message.Attachment(a))
		}
		prompts = append(prompts, prompt)
	})
	return prompts, err
}

func (s *Store) AttemptCarried(ctx context.Context, id int64) (int, error) {
	n, err := s.q.AttemptRestartCarry(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("count restore of carried item %d: %w", id, err)
	}
	return int(n), nil
}

func (s *Store) RefundCarried(ctx context.Context, id int64) error {
	if err := s.q.RefundRestartCarryAttempt(ctx, id); err != nil {
		return fmt.Errorf("refund restore of carried item %d: %w", id, err)
	}
	return nil
}

func (s *Store) DeleteCarried(ctx context.Context, id int64) error {
	if err := s.q.DeleteRestartCarry(ctx, id); err != nil {
		return fmt.Errorf("delete carried item %d: %w", id, err)
	}
	return nil
}

func (s *Store) CarrySteers(ctx context.Context, owner jobstore.Runner, steers []Steers) error {
	var items []carried
	for _, st := range steers {
		items = append(items, carried{sessionID: st.RootSessionID, item: st})
	}
	return s.carry(ctx, owner, kindSteers, items)
}

// TakeSteers takes the steers instanceID carried for the root sessions
// here reports.
func (s *Store) TakeSteers(ctx context.Context, instanceID string, here func(sessionID string) bool) ([]Steers, error) {
	return take(ctx, s, instanceID, kindSteers, here, func(st *Steers, sessionID string) { st.RootSessionID = sessionID })
}

func (s *Store) CarryGrants(ctx context.Context, owner jobstore.Runner, grants []Grants) error {
	var items []carried
	for _, g := range grants {
		payload := grantsPayload{AutoApprove: g.AutoApprove}
		for _, r := range g.Rules {
			rule := rulePayload{ToolPattern: r.ToolPattern, Action: r.Action}
			for _, sub := range r.SubRules {
				rule.SubRules = append(rule.SubRules, subRulePayload(sub))
			}
			payload.Rules = append(payload.Rules, rule)
		}
		items = append(items, carried{sessionID: g.SessionID, item: payload})
	}
	return s.carry(ctx, owner, kindGrants, items)
}

// TakeGrants takes the grants instanceID carried for the sessions here
// reports.
func (s *Store) TakeGrants(ctx context.Context, instanceID string, here func(sessionID string) bool) ([]Grants, error) {
	var grants []Grants
	_, err := take(ctx, s, instanceID, kindGrants, here, func(g *grantsPayload, sessionID string) {
		out := Grants{SessionID: sessionID, AutoApprove: g.AutoApprove}
		for _, r := range g.Rules {
			rule := config.PermissionRule{ToolPattern: r.ToolPattern, Action: r.Action}
			for _, sub := range r.SubRules {
				rule.SubRules = append(rule.SubRules, config.PermissionSubRule(sub))
			}
			out.Rules = append(out.Rules, rule)
		}
		grants = append(grants, out)
	})
	return grants, err
}

type (
	promptPayload struct {
		Prompt      string              `json:"prompt"`
		Text        string              `json:"text"`
		Attachments []attachmentPayload `json:"attachments,omitempty"`
		Skills      []string            `json:"skills,omitempty"`
		Paused      bool                `json:"paused,omitempty"`
	}
	attachmentPayload struct {
		FilePath string `json:"file_path"`
		FileName string `json:"file_name"`
		MimeType string `json:"mime_type"`
		Content  []byte `json:"content"`
	}
	grantsPayload struct {
		AutoApprove bool          `json:"auto_approve"`
		Rules       []rulePayload `json:"rules,omitempty"`
	}
	rulePayload struct {
		ToolPattern string                  `json:"tool_pattern"`
		Action      config.PermissionAction `json:"action,omitempty"`
		SubRules    []subRulePayload        `json:"sub_rules,omitempty"`
	}
	subRulePayload struct {
		InputPattern string                  `json:"input_pattern"`
		Action       config.PermissionAction `json:"action"`
	}
)

type carried struct {
	sessionID string
	item      any
}

func (s *Store) carry(ctx context.Context, owner jobstore.Runner, kind string, items []carried) error {
	if len(items) == 0 {
		return nil
	}
	type row struct {
		SessionID string `json:"session_id"`
		Payload   string `json:"payload"`
	}
	var rows []row
	for _, c := range items {
		payload, err := json.Marshal(c.item)
		if err != nil {
			return fmt.Errorf("encode carried %s for session %s: %w", kind, c.sessionID, err)
		}
		rows = append(rows, row{SessionID: c.sessionID, Payload: string(payload)})
	}
	batch, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("encode carried %s: %w", kind, err)
	}
	err = s.q.InsertRestartCarry(ctx, db.InsertRestartCarryParams{
		InstanceID: owner.InstanceID,
		Pid:        int64(owner.PID),
		StartToken: owner.StartToken,
		Kind:       kind,
		CreatedAt:  s.now().UnixMilli(),
		Items:      string(batch),
	})
	if err != nil {
		return fmt.Errorf("carry %d %s items: %w", len(items), kind, err)
	}
	return nil
}

func list[T any](ctx context.Context, s *Store, instanceID, kind string, fill func(item *T, r db.RestartCarry)) ([]T, error) {
	rows, err := s.q.ListRestartCarry(ctx, db.ListRestartCarryParams{InstanceID: instanceID, Kind: kind})
	if err != nil {
		return nil, fmt.Errorf("list carried %s of %s: %w", kind, instanceID, err)
	}
	items := make([]T, 0, len(rows))
	for _, r := range rows {
		var item T
		if err := json.Unmarshal([]byte(r.Payload), &item); err != nil {
			return nil, fmt.Errorf("decode carried %s %d: %w", kind, r.ID, err)
		}
		fill(&item, r)
		items = append(items, item)
	}
	return items, nil
}

func take[T any](ctx context.Context, s *Store, instanceID, kind string, here func(sessionID string) bool, fill func(item *T, sessionID string)) ([]T, error) {
	var ids []int64
	var taken []T
	_, err := list(ctx, s, instanceID, kind, func(item *T, r db.RestartCarry) {
		if !here(r.SessionID) {
			return
		}
		ids = append(ids, r.ID)
		fill(item, r.SessionID)
		taken = append(taken, *item)
	})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := s.DeleteCarried(ctx, id); err != nil {
			return nil, err
		}
	}
	return taken, nil
}

func flag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Store) Owners(ctx context.Context) ([]jobstore.Runner, error) {
	rows, err := s.q.ListRestartOwners(ctx)
	if err != nil {
		return nil, fmt.Errorf("list restart owners: %w", err)
	}
	var owners []jobstore.Runner
	for _, r := range rows {
		owners = append(owners, jobstore.Runner{InstanceID: r.InstanceID, PID: int(r.Pid), StartToken: r.StartToken})
	}
	return owners, nil
}
