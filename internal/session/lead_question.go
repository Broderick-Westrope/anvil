package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
)

// QuestionState is where a lead's question to the chief stands.
type QuestionState string

const (
	QuestionOpen      QuestionState = "open"
	QuestionProposed  QuestionState = "proposed"
	QuestionAnswered  QuestionState = "answered"
	QuestionDismissed QuestionState = "dismissed"
)

// Valid reports whether s is one of the question states.
func (s QuestionState) Valid() bool {
	switch s {
	case QuestionOpen, QuestionProposed, QuestionAnswered, QuestionDismissed:
		return true
	}
	return false
}

// WakeHeldReason is why a wake of the chief was held with a question
// pending. Its values are identifiers; clients word them.
type WakeHeldReason string

const (
	WakeHeldNone WakeHeldReason = ""
	// WakeHeldBudget is a lead past its question budget, which only a lead
	// asking in a loop reaches.
	WakeHeldBudget WakeHeldReason = "budget"
	// WakeHeldPaused is the chief's prompt queue being paused.
	WakeHeldPaused WakeHeldReason = "paused"
	// WakeHeldDraft is a client composing a draft or navigating branches in
	// the chief session.
	WakeHeldDraft WakeHeldReason = "draft"
	// WakeHeldRestart is a question recovered after a restart, which waits
	// for the chief's next turn or wake.
	WakeHeldRestart WakeHeldReason = "restart"
)

// ChiefVerdict is the chief's first action on a lead's question, which
// says whether it settled the question alone. Later actions never change
// it, a person's answer never sets it, and an answer or dismissal that
// comes back unread clears it, since it settled nothing.
type ChiefVerdict string

const (
	ChiefVerdictNone      ChiefVerdict = ""
	ChiefVerdictAnswered  ChiefVerdict = "answered"
	ChiefVerdictProposed  ChiefVerdict = "proposed"
	ChiefVerdictDismissed ChiefVerdict = "dismissed"
)

// Valid reports whether v is one of the verdicts, ChiefVerdictNone
// included.
func (v ChiefVerdict) Valid() bool {
	switch v {
	case ChiefVerdictNone, ChiefVerdictAnswered, ChiefVerdictProposed, ChiefVerdictDismissed:
		return true
	}
	return false
}

// MaxQuestionListLimit caps QuestionFilter.Limit.
const MaxQuestionListLimit = 500

var (
	// ErrQuestionListLimit refuses a question listing without a positive
	// limit.
	ErrQuestionListLimit = errors.New("a question listing needs a positive limit")
	// ErrNotALead refuses a question from a session that isn't a lead.
	ErrNotALead = errors.New("the session isn't a lead")
	// ErrQuestionNotFound is returned for an unknown question ID.
	ErrQuestionNotFound = errors.New("no such question")
	// ErrAnswerInFlight refuses a change to a question whose answer was
	// sent and the lead hasn't read yet.
	ErrAnswerInFlight = errors.New("already answered, waiting for the lead to read it")
	// ErrQuestionResolved refuses a change to an answered or dismissed
	// question.
	ErrQuestionResolved = errors.New("the question is already resolved")
)

// LeadQuestion is a question a lead asked the chief with ask_chief.
type LeadQuestion struct {
	ID                            int64
	LeadSessionID, ChiefSessionID string
	Body                          string
	State                         QuestionState
	Proposal                      string
	// Answer is the answer sent to the lead, kept while it's in flight
	// (AnswerSentAt set, State still open or proposed) and once it's read.
	// For a Dismissal, it's the reason sent.
	Answer string
	// Dismissal marks an Answer that dismisses the question: once the lead
	// reads it, the question is dismissed rather than answered.
	Dismissal bool
	// The times are Unix milliseconds, 0 until set. UpdatedAt grows with
	// every change a reader sees, so of two copies the larger is newer.
	AnswerSentAt, WakeHeldAt, CreatedAt, ResolvedAt, NotifiedAt, UpdatedAt int64
	// ChiefVerdict is the chief's first action on the question, with the
	// reason it gave; none while it has taken none.
	ChiefVerdict ChiefVerdict
	ChiefReason  string
	// WakeHeldReason is why the question's last held wake was held; none
	// while no wake was held.
	WakeHeldReason WakeHeldReason

	// What its notice shows about the lead: its handle, its session's
	// title, and the command it was started on, if any.
	Handle, LeadTitle, Command string
	Interactive                bool
}

func (q LeadQuestion) IsChiefAsk() bool {
	return q.LeadSessionID != "" && q.LeadSessionID == q.ChiefSessionID
}

// fromQuestionRow is a question as its queries return it; the list
// queries' rows convert to GetQuestionRow, having the same fields.
func fromQuestionRow(row db.GetQuestionRow) LeadQuestion {
	return LeadQuestion{
		ID: row.ID, LeadSessionID: row.LeadSessionID, ChiefSessionID: row.ChiefSessionID,
		Body: row.Body, State: QuestionState(row.State), Proposal: row.Proposal, Answer: row.Answer, Dismissal: row.Dismissal == 1,
		AnswerSentAt: row.AnswerSentAt.Int64, WakeHeldAt: row.WakeHeldAt.Int64, CreatedAt: row.CreatedAt,
		ResolvedAt: row.ResolvedAt.Int64, NotifiedAt: row.NotifiedAt.Int64, UpdatedAt: row.UpdatedAt,
		ChiefVerdict: ChiefVerdict(row.ChiefVerdict), ChiefReason: row.ChiefReason,
		WakeHeldReason: WakeHeldReason(row.WakeHeldReason),
		Handle:         row.Handle, LeadTitle: row.LeadTitle, Command: row.Command, Interactive: row.Interactive == 1,
	}
}

func (s *service) CreateQuestion(ctx context.Context, leadSessionID, body string, now time.Time) (LeadQuestion, error) {
	res, err := s.q.CreateQuestion(ctx, db.CreateQuestionParams{Body: body, CreatedAt: now.UnixMilli(), LeadSessionID: leadSessionID})
	if err != nil {
		return LeadQuestion{}, fmt.Errorf("create question from %s: %w", leadSessionID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return LeadQuestion{}, fmt.Errorf("create question from %s: %w", leadSessionID, err)
	}
	if n == 0 {
		return LeadQuestion{}, fmt.Errorf("create question from %s: %w", leadSessionID, ErrNotALead)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return LeadQuestion{}, fmt.Errorf("create question from %s: %w", leadSessionID, err)
	}
	return s.GetQuestion(ctx, id)
}

func (s *service) CreateChiefAsk(ctx context.Context, chiefID, body, proposal string, now time.Time) (LeadQuestion, error) {
	res, err := s.q.CreateChiefAsk(ctx, db.CreateChiefAskParams{Body: body, Proposal: proposal, CreatedAt: now.UnixMilli(), ChiefSessionID: chiefID})
	if err != nil {
		return LeadQuestion{}, fmt.Errorf("create an ask from %s: %w", chiefID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return LeadQuestion{}, fmt.Errorf("create an ask from %s: %w", chiefID, err)
	}
	if n == 0 {
		return LeadQuestion{}, fmt.Errorf("create an ask from %s: %w", chiefID, sql.ErrNoRows)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return LeadQuestion{}, fmt.Errorf("create an ask from %s: %w", chiefID, err)
	}
	return s.GetQuestion(ctx, id)
}

func (s *service) ResolveChiefAsk(ctx context.Context, id int64, dismiss bool, text string, now time.Time) (bool, error) {
	params := db.ResolveChiefAskParams{State: string(QuestionAnswered), Answer: text, ResolvedAt: millis(now), ID: id}
	if dismiss {
		params.State, params.Dismissal = string(QuestionDismissed), 1
	}
	n, err := s.q.ResolveChiefAsk(ctx, params)
	if err != nil {
		return false, fmt.Errorf("resolve ask q%d: %w", id, err)
	}
	return n == 1, nil
}

func (s *service) ListChiefAsks(ctx context.Context, chiefID string) ([]LeadQuestion, error) {
	open, err := s.ListOpenQuestions(ctx, chiefID)
	if err != nil {
		return nil, err
	}
	var asks []LeadQuestion
	for _, q := range open {
		if q.IsChiefAsk() {
			asks = append(asks, q)
		}
	}
	return asks, nil
}

func (s *service) LastQuestionID(ctx context.Context, leadSessionID string) (int64, error) {
	id, err := s.q.LastQuestionID(ctx, leadSessionID)
	if err != nil {
		return 0, fmt.Errorf("find lead %s's last question: %w", leadSessionID, err)
	}
	return id, nil
}

func (s *service) GetQuestion(ctx context.Context, id int64) (LeadQuestion, error) {
	row, err := s.q.GetQuestion(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return LeadQuestion{}, fmt.Errorf("get question q%d: %w", id, ErrQuestionNotFound)
	}
	if err != nil {
		return LeadQuestion{}, fmt.Errorf("get question q%d: %w", id, err)
	}
	return fromQuestionRow(row), nil
}

func (s *service) ListUndeliveredQuestions(ctx context.Context, chiefID string) ([]LeadQuestion, error) {
	rows, err := s.q.ListUndeliveredQuestions(ctx, chiefID)
	if err != nil {
		return nil, fmt.Errorf("list undelivered questions of %s: %w", chiefID, err)
	}
	var questions []LeadQuestion
	for _, row := range rows {
		questions = append(questions, fromQuestionRow(db.GetQuestionRow(row)))
	}
	return questions, nil
}

func (s *service) ListOpenQuestions(ctx context.Context, chiefID string) ([]LeadQuestion, error) {
	rows, err := s.q.ListOpenQuestions(ctx, chiefID)
	if err != nil {
		return nil, fmt.Errorf("list open questions of %s: %w", chiefID, err)
	}
	var questions []LeadQuestion
	for _, row := range rows {
		questions = append(questions, fromQuestionRow(db.GetQuestionRow(row)))
	}
	return questions, nil
}

// QuestionFilter picks the questions ListQuestions returns. Its zero
// fields match every question.
type QuestionFilter struct {
	ChiefSessionID string
	State          QuestionState
	ChiefVerdict   ChiefVerdict
	// Since keeps questions asked at or after it, in Unix milliseconds.
	Since int64
	// Limit is required, and capped at MaxQuestionListLimit.
	Limit int
}

func (s *service) ListQuestions(ctx context.Context, filter QuestionFilter) ([]LeadQuestion, error) {
	if filter.Limit <= 0 {
		return nil, fmt.Errorf("list questions with limit %d: %w", filter.Limit, ErrQuestionListLimit)
	}
	rows, err := s.q.ListQuestions(ctx, db.ListQuestionsParams{
		ChiefSessionID: filter.ChiefSessionID, State: string(filter.State), ChiefVerdict: string(filter.ChiefVerdict),
		Since: filter.Since, MaxRows: int64(min(filter.Limit, MaxQuestionListLimit)),
	})
	if err != nil {
		return nil, fmt.Errorf("list questions: %w", err)
	}
	var questions []LeadQuestion
	for _, row := range rows {
		questions = append(questions, fromQuestionRow(db.GetQuestionRow(row)))
	}
	return questions, nil
}

func (s *service) ListLeadQuestions(ctx context.Context, leadSessionID string) ([]LeadQuestion, error) {
	rows, err := s.q.ListLeadQuestions(ctx, leadSessionID)
	if err != nil {
		return nil, fmt.Errorf("list questions of %s: %w", leadSessionID, err)
	}
	var questions []LeadQuestion
	for _, row := range rows {
		questions = append(questions, fromQuestionRow(db.GetQuestionRow(row)))
	}
	return questions, nil
}

func (s *service) ListInFlightAnswers(ctx context.Context, chiefID string) ([]LeadQuestion, error) {
	rows, err := s.q.ListInFlightAnswers(ctx, chiefID)
	if err != nil {
		return nil, fmt.Errorf("list answers in flight of %s: %w", chiefID, err)
	}
	var questions []LeadQuestion
	for _, row := range rows {
		questions = append(questions, fromQuestionRow(db.GetQuestionRow(row)))
	}
	return questions, nil
}

func (s *service) ClaimQuestionNotices(ctx context.Context, tx *sql.Tx, ids []int64, at time.Time) ([]int64, error) {
	qtx := s.q.WithTx(tx)
	var won []int64
	for _, id := range ids {
		n, err := qtx.ClaimQuestionNotice(ctx, db.ClaimQuestionNoticeParams{NotifiedAt: millis(at), ID: id})
		if err != nil {
			return nil, fmt.Errorf("claim notice of q%d: %w", id, err)
		}
		if n == 1 {
			won = append(won, id)
		}
	}
	return won, nil
}

// changeUnresolved checks the result of update, which changes question id
// only while it's open or proposed with no answer in flight, and otherwise
// says why it couldn't.
func (s *service) changeUnresolved(ctx context.Context, id int64, update func() (int64, error)) error {
	n, err := update()
	if err != nil {
		return fmt.Errorf("update question q%d: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	q, err := s.GetQuestion(ctx, id)
	switch {
	case err != nil:
		return err
	case q.State == QuestionAnswered || q.State == QuestionDismissed:
		return fmt.Errorf("question q%d is %s: %w", id, q.State, ErrQuestionResolved)
	default:
		return fmt.Errorf("question q%d: %w", id, ErrAnswerInFlight)
	}
}

func (s *service) ProposeAnswer(ctx context.Context, id int64, proposal, reason string) error {
	return s.changeUnresolved(ctx, id, func() (int64, error) {
		return s.q.ProposeAnswer(ctx, db.ProposeAnswerParams{Proposal: proposal, ChiefReason: reason, UpdatedAt: time.Now().UnixMilli(), ID: id})
	})
}

func (s *service) BeginAnswer(ctx context.Context, id int64, answer string, now time.Time) error {
	return s.beginAnswer(ctx, id, db.BeginAnswerParams{Answer: answer}, now)
}

func (s *service) BeginChiefAnswer(ctx context.Context, id int64, answer, reason string, now time.Time) error {
	return s.beginAnswer(ctx, id, db.BeginAnswerParams{Answer: answer, ChiefVerdict: string(ChiefVerdictAnswered), ChiefReason: reason}, now)
}

func (s *service) BeginDismissal(ctx context.Context, id int64, reason string, now time.Time) error {
	return s.beginAnswer(ctx, id, db.BeginAnswerParams{
		Answer: reason, Dismissal: 1, ChiefVerdict: string(ChiefVerdictDismissed), ChiefReason: reason,
	}, now)
}

func (s *service) beginAnswer(ctx context.Context, id int64, params db.BeginAnswerParams, now time.Time) error {
	params.ID = id
	params.AnswerSentAt = millis(now)
	return s.changeUnresolved(ctx, id, func() (int64, error) {
		return s.q.BeginAnswer(ctx, params)
	})
}

// AnswerRead is an answer or dismissal a lead read: its question, and the
// answer_sent_at it was sent with, which tells it from a later one.
type AnswerRead struct {
	QuestionID int64
	SentAt     int64
}

func (s *service) MarkQuestionsRead(ctx context.Context, tx *sql.Tx, read []AnswerRead, now time.Time) error {
	qtx := s.q.WithTx(tx)
	for _, r := range read {
		err := qtx.MarkQuestionRead(ctx, db.MarkQuestionReadParams{
			ResolvedAt: millis(now), ID: r.QuestionID, AnswerSentAt: sql.NullInt64{Int64: r.SentAt, Valid: true},
		})
		if err != nil {
			return fmt.Errorf("mark the answer to q%d read: %w", r.QuestionID, err)
		}
	}
	return nil
}

func (s *service) ReturnAnswer(ctx context.Context, id, sentAt int64) (bool, error) {
	n, err := s.q.ReturnAnswer(ctx, db.ReturnAnswerParams{ID: id, UpdatedAt: time.Now().UnixMilli(), AnswerSentAt: sql.NullInt64{Int64: sentAt, Valid: true}})
	if err != nil {
		return false, fmt.Errorf("return the answer to q%d: %w", id, err)
	}
	return n == 1, nil
}

func (s *service) HoldQuestionWakes(ctx context.Context, ids []int64, now time.Time, reason WakeHeldReason) ([]int64, error) {
	var changed []int64
	for _, id := range ids {
		n, err := s.q.HoldQuestionWake(ctx, db.HoldQuestionWakeParams{WakeHeldAt: millis(now), WakeHeldReason: string(reason), ID: id})
		if err != nil {
			return changed, fmt.Errorf("hold wake for q%d: %w", id, err)
		}
		if n == 1 {
			changed = append(changed, id)
		}
	}
	return changed, nil
}

// millis is t in Unix milliseconds, as the chief and lead tables store it.
func millis(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.UnixMilli(), Valid: true}
}
