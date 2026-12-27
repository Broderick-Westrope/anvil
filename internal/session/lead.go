package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/google/uuid"
)

var (
	// ErrChiefHasOpenLeads refuses a new chief session while the current
	// one has unclosed leads, which resume could no longer reach.
	ErrChiefHasOpenLeads = errors.New("the chief session has unclosed leads")
	// ErrDeleteChief refuses deleting the chief session: the cascade would
	// orphan its leads.
	ErrDeleteChief = errors.New("the chief session can't be deleted")
	// ErrDeleteOpenLead refuses deleting a lead until it's closed.
	ErrDeleteOpenLead = errors.New("an unclosed lead session can't be deleted; close it first")
	// ErrChiefReadOnly refuses a write to the chief session from a process
	// that doesn't hold the chief lease.
	ErrChiefReadOnly = errors.New("this is the chief of staff's session; only the anvil --chief window can write to it")
)

// RefuseChiefWrite refuses a write to sessionID when it is the session
// marked as the chief and this process doesn't hold the chief lease
// (holdsLease false). A mark that can't be read refuses too, since the
// chief's process may be writing there; with no chief marked, every write
// goes through.
func RefuseChiefWrite(ctx context.Context, leads Leads, holdsLease bool, sessionID string) error {
	if holdsLease {
		return nil
	}
	chief, err := leads.ChiefSessionID(ctx)
	if err != nil {
		return fmt.Errorf("check whether session %s is the chief's: %w", sessionID, err)
	}
	if chief != "" && chief == sessionID {
		return ErrChiefReadOnly
	}
	return nil
}

// Lead is a background child of the chief of staff that owns one piece of
// work. Its handle and parent are in subagents and its phrase is its
// session's title.
type Lead struct {
	SessionID      string
	ChiefSessionID string
	// Label is the free text the chief gave the lead when it started it;
	// "" for leads from before labels.
	Label string
	// Command is the slash command (SlashName) the lead was started on,
	// with its raw Arguments and its COMMAND.md Location; all empty for a
	// lead started on a brief.
	Command, Arguments, Location string
	// Interactive marks a command whose questions go to the user
	// unanswered.
	Interactive bool
	// CreatedAt, ClosedAt and ViewedAt are Unix milliseconds; ClosedAt
	// ViewedAt are 0 until set.
	CreatedAt, ClosedAt, ViewedAt int64
	// Asked is what the user asked that led the chief to start the lead;
	// nil when that isn't known for sure, and for leads from before it.
	Asked *LeadAsked
}

// LeadAskedKind says what the user wrote that a lead's Asked holds.
type LeadAskedKind string

const (
	// LeadAskedPrompt is a prompt the user typed to the chief.
	LeadAskedPrompt LeadAskedKind = "prompt"
	// LeadAskedAnswer is the user's answer to one of the chief's asks.
	LeadAskedAnswer LeadAskedKind = "answer"
)

// LeadAsked is what the user asked that led the chief to start a lead.
type LeadAsked struct {
	Kind LeadAskedKind `json:"kind"`
	// Text is the prompt as typed, or the answer, cut to its first 500
	// characters; attachments are named, not inlined.
	Text string `json:"text"`
	// Question is the chief's ask the user answered, "" for a prompt.
	Question string `json:"question,omitempty"`
	// At is when the chief's run started, in Unix milliseconds.
	At int64 `json:"at"`
	// ChiefMessageID is the chief's message holding the prompt or answer.
	ChiefMessageID string `json:"chief_message_id,omitempty"`
	// Via is the handle of the lead it was inherited from: the one lead
	// whose report the chief was acting on.
	Via string `json:"via,omitempty"`
}

func encodeAsked(asked *LeadAsked) (sql.NullString, error) {
	if asked == nil {
		return sql.NullString{}, nil
	}
	b, err := json.Marshal(asked)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: string(b), Valid: true}, nil
}

// decodeAsked reads lead's stored Asked, nil for none or for one that can't
// be read or is of a kind other than prompt or answer, which only shows less.
func decodeAsked(lead string, stored sql.NullString) *LeadAsked {
	if !stored.Valid {
		return nil
	}
	var asked LeadAsked
	err := json.Unmarshal([]byte(stored.String), &asked)
	if err != nil {
		slog.Debug("Ignoring a lead's unreadable asked", "lead", lead, "error", err)
		return nil
	}
	if asked.Kind != LeadAskedPrompt && asked.Kind != LeadAskedAnswer {
		return nil
	}
	return &asked
}

// Leads keeps the chief marker, its leads and their questions to the
// chief.
type Leads interface {
	// ChiefSessionID returns the session marked as the chief, or "" when
	// none is.
	ChiefSessionID(ctx context.Context) (string, error)
	// CreateChiefSession creates a session in workingDir and moves the
	// chief mark to it in one transaction. It fails with
	// ErrChiefHasOpenLeads while the current chief has unclosed leads.
	CreateChiefSession(ctx context.Context, title, workingDir string) (Session, error)
	// CreateLeadSubagent stores sub as CreateSubagent does, lead in sub's
	// session, and call, the lead's first task call, in one transaction,
	// so a lead that never started leaves nothing behind.
	CreateLeadSubagent(ctx context.Context, sub Subagent, lead Lead, call SubagentCall) (Subagent, error)
	// GetLead returns the lead in sessionID, or ok false when that session
	// isn't a lead.
	GetLead(ctx context.Context, sessionID string) (lead Lead, ok bool, err error)
	// ChiefLeads returns chiefID's leads, oldest first, leaving out closed
	// ones unless includeClosed.
	ChiefLeads(ctx context.Context, chiefID string, includeClosed bool) ([]ChiefLead, error)
	// ChiefLeadsClosedSince is ChiefLeads with the closed leads closed at
	// or after closedSince, in Unix milliseconds.
	ChiefLeadsClosedSince(ctx context.Context, chiefID string, closedSince int64) ([]ChiefLead, error)
	// ChiefLeadsIn returns chiefID's leads among sessionIDs, open or
	// closed, in sessionIDs' order, reading only those leads.
	ChiefLeadsIn(ctx context.Context, chiefID string, sessionIDs []string) ([]ChiefLead, error)
	// EndLeadCloseCall ends the background call id, which resumed a lead
	// to close it, as EndBackgroundSubagentCall does. In the same
	// transaction it marks the lead closed at now when state is completed
	// and no question keeps it open: one asked since the close started,
	// after question lastQuestion (LastQuestionID then), or one still open
	// or proposed. notice builds the call's notice from whether it closed
	// and the questions that kept it open. It reports whether instanceID
	// still ran the call.
	EndLeadCloseCall(ctx context.Context, id, instanceID string, state SubagentCallState, lastQuestion int64, notice func(closed bool, blocking []int64) string, now time.Time) (bool, error)
	// MarkLeadViewed records that the user viewed the lead at now.
	MarkLeadViewed(ctx context.Context, sessionID string, now time.Time) error

	// CreateQuestion stores an open question from the lead in
	// leadSessionID to its chief. It fails with ErrNotALead when that
	// session isn't a lead.
	CreateQuestion(ctx context.Context, leadSessionID, body string, now time.Time) (LeadQuestion, error)
	// CreateChiefAsk stores the chief's own question to the user, open, or
	// proposed when proposal isn't empty, and notified from the start, so
	// it never comes back to the chief as a question notice. It fails with
	// sql.ErrNoRows when there's no session chiefID.
	CreateChiefAsk(ctx context.Context, chiefID, body, proposal string, now time.Time) (LeadQuestion, error)
	// ResolveChiefAsk marks the chief ask id answered with text, or
	// dismissed with text as the reason, while it's open or proposed. It
	// reports whether it changed it: false for a resolved ask or a lead's
	// question.
	ResolveChiefAsk(ctx context.Context, id int64, dismiss bool, text string, now time.Time) (bool, error)
	// ListChiefAsks returns chiefID's open and proposed asks, oldest first.
	ListChiefAsks(ctx context.Context, chiefID string) ([]LeadQuestion, error)
	// LastQuestionID returns the ID of the newest question the lead in
	// leadSessionID asked, or 0 when it has asked none.
	LastQuestionID(ctx context.Context, leadSessionID string) (int64, error)
	// GetQuestion fails with ErrQuestionNotFound for an unknown id.
	GetQuestion(ctx context.Context, id int64) (LeadQuestion, error)
	// ListUndeliveredQuestions returns chiefID's questions whose notice
	// hasn't reached it, oldest first.
	ListUndeliveredQuestions(ctx context.Context, chiefID string) ([]LeadQuestion, error)
	// ListOpenQuestions returns chiefID's open and proposed questions,
	// oldest first.
	ListOpenQuestions(ctx context.Context, chiefID string) ([]LeadQuestion, error)
	// ListQuestions returns the questions filter matches, newest first.
	// It fails with ErrQuestionListLimit when filter.Limit isn't positive.
	ListQuestions(ctx context.Context, filter QuestionFilter) ([]LeadQuestion, error)
	// ListLeadQuestions returns the questions leadSessionID asked, oldest
	// first.
	ListLeadQuestions(ctx context.Context, leadSessionID string) ([]LeadQuestion, error)
	// ListInFlightAnswers returns chiefID's questions with an answer sent
	// and not yet read.
	ListInFlightAnswers(ctx context.Context, chiefID string) ([]LeadQuestion, error)
	// ClaimQuestionNotices marks, in tx, the notices of the questions ids
	// as delivered at at, and returns those no one had delivered.
	ClaimQuestionNotices(ctx context.Context, tx *sql.Tx, ids []int64, at time.Time) ([]int64, error)
	// ProposeAnswer stores the chief's proposal and sets proposed. When
	// it's the chief's first action on the question, its verdict becomes
	// proposed, with reason.
	ProposeAnswer(ctx context.Context, id int64, proposal, reason string) error
	// BeginAnswer stores the answer a person is sending and when, leaving
	// the question open or proposed until the lead reads it. It fails with
	// ErrAnswerInFlight while another answer or dismissal is in flight,
	// and with ErrQuestionResolved once it's answered or dismissed. It
	// leaves the chief's verdict alone.
	BeginAnswer(ctx context.Context, id int64, answer string, now time.Time) error
	// BeginChiefAnswer is BeginAnswer for the chief's answer: when it's
	// the chief's first action on the question, its verdict becomes
	// answered, with reason.
	BeginChiefAnswer(ctx context.Context, id int64, answer, reason string, now time.Time) error
	// BeginDismissal is BeginAnswer for the chief's dismissal with reason:
	// the question is dismissed once the lead reads it. When it's the
	// chief's first action, its verdict becomes dismissed, with reason.
	BeginDismissal(ctx context.Context, id int64, reason string, now time.Time) error
	// MarkQuestionsRead marks, in tx, each question in read whose answer or
	// dismissal sent at its SentAt is still in flight as answered or
	// dismissed: the lead read it. A stale read leaves a later answer in
	// flight.
	MarkQuestionsRead(ctx context.Context, tx *sql.Tx, read []AnswerRead, now time.Time) error
	// ReturnAnswer clears the answer or dismissal sent at sentAt (Unix
	// milliseconds) while it's in flight, leaving the question open or
	// proposed as it was. One the lead read, or a later one, stays. It
	// reports whether it cleared one.
	ReturnAnswer(ctx context.Context, id, sentAt int64) (bool, error)
	// HoldQuestionWakes records that a wake was refused for reason with
	// the questions ids pending, keeping the first time and the latest
	// reason. It returns the questions newly held or held for a new reason.
	HoldQuestionWakes(ctx context.Context, ids []int64, now time.Time, reason WakeHeldReason) ([]int64, error)
}

func (s *service) ChiefSessionID(ctx context.Context) (string, error) {
	id, err := s.q.GetChiefSessionID(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read chief session: %w", err)
	}
	return id, nil
}

func (s *service) CreateChiefSession(ctx context.Context, title, workingDir string) (Session, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, fmt.Errorf("begin chief session: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	qtx := s.q.WithTx(tx)
	open, err := qtx.CountChiefOpenLeads(ctx)
	if err != nil {
		return Session{}, fmt.Errorf("count the chief's open leads: %w", err)
	}
	if open > 0 {
		return Session{}, fmt.Errorf("%w (%d open)", ErrChiefHasOpenLeads, open)
	}
	dbSession, err := qtx.CreateSession(ctx, db.CreateSessionParams{
		ID:    uuid.New().String(),
		Title: title,
		// The chief's work changes by the hour, so a title drawn from its
		// first reply would soon mislead.
		TitleIsCustom: 1,
		WorkingDir:    workingDir,
	})
	if err != nil {
		return Session{}, fmt.Errorf("create chief session: %w", err)
	}
	err = qtx.MarkChiefSession(ctx, db.MarkChiefSessionParams{SessionID: dbSession.ID, UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		return Session{}, fmt.Errorf("mark chief session %s: %w", dbSession.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return Session{}, fmt.Errorf("commit chief session: %w", err)
	}
	sess := s.fromDBItem(dbSession)
	s.Publish(pubsub.CreatedEvent, sess)
	return sess, nil
}

// deletionRefusal says why sessionID mustn't be deleted, or returns nil.
func deletionRefusal(ctx context.Context, qtx *db.Queries, sessionID string) error {
	blockers, err := qtx.SessionDeletionBlockers(ctx, sessionID)
	switch {
	case err != nil:
		return fmt.Errorf("check session %s is deletable: %w", sessionID, err)
	case blockers.Chief == 1:
		return ErrDeleteChief
	case blockers.OpenLead == 1:
		return ErrDeleteOpenLead
	}
	return nil
}

func (s *service) CreateLeadSubagent(ctx context.Context, sub Subagent, lead Lead, call SubagentCall) (Subagent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Subagent{}, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	sub, err = s.createSubagent(ctx, tx, sub)
	if err != nil {
		return Subagent{}, err
	}
	qtx := s.q.WithTx(tx)
	lead.SessionID = sub.SessionID
	if err := createLead(ctx, qtx, lead); err != nil {
		return Subagent{}, err
	}
	if err := createSubagentCall(ctx, qtx, call); err != nil {
		return Subagent{}, fmt.Errorf("create lead %s's first call: %w", sub.SessionID, err)
	}
	if err := tx.Commit(); err != nil {
		return Subagent{}, fmt.Errorf("commit lead %s: %w", sub.SessionID, err)
	}
	return sub, nil
}

func createLead(ctx context.Context, qtx *db.Queries, lead Lead) error {
	created := lead.CreatedAt
	if created == 0 {
		created = time.Now().UnixMilli()
	}
	asked, err := encodeAsked(lead.Asked)
	if err != nil {
		return fmt.Errorf("encode lead %s's asked: %w", lead.SessionID, err)
	}
	err = qtx.CreateLead(ctx, db.CreateLeadParams{
		SessionID: lead.SessionID, ChiefSessionID: lead.ChiefSessionID, Label: lead.Label, Command: lead.Command, Arguments: lead.Arguments,
		CommandLocation: lead.Location, Interactive: boolInt(lead.Interactive), CreatedAt: created, Asked: asked,
	})
	if err != nil {
		return fmt.Errorf("create lead %s: %w", lead.SessionID, err)
	}
	return nil
}

func (s *service) GetLead(ctx context.Context, sessionID string) (Lead, bool, error) {
	row, err := s.q.GetLead(ctx, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return Lead{}, false, nil
	}
	if err != nil {
		return Lead{}, false, fmt.Errorf("get lead %s: %w", sessionID, err)
	}
	return Lead{
		SessionID: row.SessionID, ChiefSessionID: row.ChiefSessionID, Label: row.Label,
		Command: row.Command, Arguments: row.Arguments, Location: row.CommandLocation,
		Interactive: row.Interactive == 1, CreatedAt: row.CreatedAt, ClosedAt: row.ClosedAt.Int64, ViewedAt: row.ViewedAt.Int64,
		Asked: decodeAsked(row.SessionID, row.Asked),
	}, true, nil
}

func (s *service) MarkLeadViewed(ctx context.Context, sessionID string, now time.Time) error {
	err := s.q.MarkLeadViewed(ctx, db.MarkLeadViewedParams{ViewedAt: sql.NullInt64{Int64: now.UnixMilli(), Valid: true}, SessionID: sessionID})
	if err != nil {
		return fmt.Errorf("mark lead %s viewed: %w", sessionID, err)
	}
	return nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
