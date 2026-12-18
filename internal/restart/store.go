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

// CarryFormat names the shapes of resume markers and carried items. Bump
// it whenever they change: a restart refuses a target whose `serve
// --check` reports an older one, which would misread what the drain left.
const CarryFormat = 1

// Marker records a turn the drain stopped, with what its resume needs.
type Marker struct {
	ID    int64
	Owner jobstore.Runner
	// SessionID is the session the turn ran in; CallID is set for a task
	// call's child turn.
	SessionID          string
	TurnID             string
	AssistantMessageID string
	LeafMessageID      string
	CallID             string
	// LastStepFinished is false for a turn the drain deadline cancelled
	// mid-step; DueToCompact for one that stopped as it was about to
	// compact, whose resume compacts first.
	LastStepFinished bool
	DueToCompact     bool
	// The run's settings a resume rebuilds.
	AgentType         string
	Provider          string
	Model             string
	Wake              bool
	HarnessPrompt     bool
	UserTurn          bool
	Unwatched         bool
	ContinuesUserTurn bool
	// DeferredCalls are the tool calls of the turn's last step that the
	// drain deferred, in call order; the resume runs them first.
	DeferredCalls []DeferredCall
	// Attempts counts the resumes tried so far.
	Attempts int
}

// DeferredCall is a tool call a restart deferred, with what its resume
// runs it with.
type DeferredCall struct {
	ToolCallID string `json:"tool_call_id"`
	ToolName   string `json:"tool_name"`
	// Input is the call's input: the model's for a call deferred before
	// its PreToolUse hooks ran, the hooks' for one deferred after
	// (HooksRan), which the resume runs below the hooks.
	Input    string `json:"input"`
	HooksRan bool   `json:"hooks_ran,omitempty"`
	// HookContext and HookMetadata are what the hooks add to the result
	// of a call deferred after they ran.
	HookContext  string `json:"hook_context,omitempty"`
	HookMetadata string `json:"hook_metadata,omitempty"`
}

// Prompt is a session's queued user prompt: the rendered Prompt and the
// input it was rendered from.
type Prompt struct {
	ID          int64
	SessionID   string
	Prompt      string
	Text        string
	Attachments []message.Attachment
	Skills      []string
}

// Steers are human steers a stopping task call handed back undelivered.
type Steers struct {
	RootSessionID string   `json:"-"`
	SessionID     string   `json:"session_id"`
	Steers        []string `json:"steers"`
	Reason        string   `json:"reason"`
	Client        string   `json:"client"`
}

// Grants are a session's permission grants for its lifetime.
type Grants struct {
	SessionID   string
	AutoApprove bool
	Rules       []config.PermissionRule
}

// Kinds of carried item.
const (
	kindPrompt = "prompt"
	kindSteers = "steers"
	kindGrants = "grants"
)

// Store reads and writes markers and carried items.
type Store struct {
	q   db.Querier
	now func() time.Time
}

// NewStore returns a store over q.
func NewStore(q db.Querier) *Store {
	return &Store{q: q, now: time.Now}
}

// SaveMarker writes m, ignoring its ID and Attempts.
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

// CallMarker returns the marker of task call callID's child turn, and
// whether it has one.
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
		Attempts:           int(r.Attempts),
	}
	if err := json.Unmarshal([]byte(r.DeferredCalls), &m.DeferredCalls); err != nil {
		return Marker{}, fmt.Errorf("decode deferred calls of marker %d: %w", r.ID, err)
	}
	return m, nil
}

// Attempt counts one more resume of marker id and returns the count.
func (s *Store) Attempt(ctx context.Context, id int64) (int, error) {
	n, err := s.q.AttemptResumeMarker(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("count resume of marker %d: %w", id, err)
	}
	return int(n), nil
}

// DeleteMarker deletes marker id.
func (s *Store) DeleteMarker(ctx context.Context, id int64) error {
	if err := s.q.DeleteResumeMarker(ctx, id); err != nil {
		return fmt.Errorf("delete resume marker %d: %w", id, err)
	}
	return nil
}

// HasCallMarker reports whether task call callID has a marker.
func (s *Store) HasCallMarker(ctx context.Context, callID string) (bool, error) {
	n, err := s.q.HasCallResumeMarker(ctx, callID)
	if err != nil {
		return false, fmt.Errorf("look up resume marker of call %s: %w", callID, err)
	}
	return n != 0, nil
}

// CarryPrompts writes prompts after any owner carried before.
func (s *Store) CarryPrompts(ctx context.Context, owner jobstore.Runner, prompts []Prompt) error {
	for _, p := range prompts {
		payload := promptPayload{Prompt: p.Prompt, Text: p.Text, Skills: p.Skills}
		for _, a := range p.Attachments {
			payload.Attachments = append(payload.Attachments, attachmentPayload(a))
		}
		if err := s.carry(ctx, owner, p.SessionID, kindPrompt, payload); err != nil {
			return err
		}
	}
	return nil
}

// Prompts lists the prompts instanceID carried, in order. Each stays
// until DeleteCarried.
func (s *Store) Prompts(ctx context.Context, instanceID string) ([]Prompt, error) {
	var prompts []Prompt
	_, err := list(ctx, s, instanceID, kindPrompt, func(p *promptPayload, id int64, sessionID string) {
		prompt := Prompt{ID: id, SessionID: sessionID, Prompt: p.Prompt, Text: p.Text, Skills: p.Skills}
		for _, a := range p.Attachments {
			prompt.Attachments = append(prompt.Attachments, message.Attachment(a))
		}
		prompts = append(prompts, prompt)
	})
	return prompts, err
}

// DeleteCarried deletes the carried item id.
func (s *Store) DeleteCarried(ctx context.Context, id int64) error {
	if err := s.q.DeleteRestartCarry(ctx, id); err != nil {
		return fmt.Errorf("delete carried item %d: %w", id, err)
	}
	return nil
}

// CarrySteers writes handed-back steers.
func (s *Store) CarrySteers(ctx context.Context, owner jobstore.Runner, steers []Steers) error {
	for _, st := range steers {
		if err := s.carry(ctx, owner, st.RootSessionID, kindSteers, st); err != nil {
			return err
		}
	}
	return nil
}

// TakeSteers returns, and deletes, the steers instanceID carried.
func (s *Store) TakeSteers(ctx context.Context, instanceID string) ([]Steers, error) {
	return take(ctx, s, instanceID, kindSteers, func(st *Steers, sessionID string) { st.RootSessionID = sessionID })
}

// CarryGrants writes sessions' permission grants.
func (s *Store) CarryGrants(ctx context.Context, owner jobstore.Runner, grants []Grants) error {
	for _, g := range grants {
		payload := grantsPayload{AutoApprove: g.AutoApprove}
		for _, r := range g.Rules {
			rule := rulePayload{ToolPattern: r.ToolPattern, Action: r.Action}
			for _, sub := range r.SubRules {
				rule.SubRules = append(rule.SubRules, subRulePayload(sub))
			}
			payload.Rules = append(payload.Rules, rule)
		}
		if err := s.carry(ctx, owner, g.SessionID, kindGrants, payload); err != nil {
			return err
		}
	}
	return nil
}

// TakeGrants returns, and deletes, the grants instanceID carried.
func (s *Store) TakeGrants(ctx context.Context, instanceID string) ([]Grants, error) {
	var grants []Grants
	_, err := take(ctx, s, instanceID, kindGrants, func(g *grantsPayload, sessionID string) {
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

// The JSON shapes of carried items.
type (
	promptPayload struct {
		Prompt      string              `json:"prompt"`
		Text        string              `json:"text"`
		Attachments []attachmentPayload `json:"attachments,omitempty"`
		Skills      []string            `json:"skills,omitempty"`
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

func (s *Store) carry(ctx context.Context, owner jobstore.Runner, sessionID, kind string, item any) error {
	payload, err := json.Marshal(item)
	if err != nil {
		return fmt.Errorf("encode carried %s for session %s: %w", kind, sessionID, err)
	}
	err = s.q.InsertRestartCarry(ctx, db.InsertRestartCarryParams{
		InstanceID: owner.InstanceID,
		Pid:        int64(owner.PID),
		StartToken: owner.StartToken,
		SessionID:  sessionID,
		Kind:       kind,
		Payload:    string(payload),
		CreatedAt:  s.now().UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("carry %s for session %s: %w", kind, sessionID, err)
	}
	return nil
}

func list[T any](ctx context.Context, s *Store, instanceID, kind string, fill func(item *T, id int64, sessionID string)) ([]T, error) {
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
		fill(&item, r.ID, r.SessionID)
		items = append(items, item)
	}
	return items, nil
}

func take[T any](ctx context.Context, s *Store, instanceID, kind string, fill func(item *T, sessionID string)) ([]T, error) {
	var ids []int64
	items, err := list(ctx, s, instanceID, kind, func(item *T, id int64, sessionID string) {
		ids = append(ids, id)
		fill(item, sessionID)
	})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if err := s.DeleteCarried(ctx, id); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func flag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// Owners lists the instances with markers or carried items, by ID.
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
