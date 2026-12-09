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

var (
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
	// The times are Unix milliseconds, 0 until set.
	AnswerSentAt, WakeHeldAt, CreatedAt, ResolvedAt, NotifiedAt int64

	// What its notice shows about the lead: its handle, its session's
	// title, and the command it was started on, if any.
	Handle, LeadTitle, Command string
	Interactive                bool
}

// fromQuestionRow is a question as its queries return it; the list
// queries' rows convert to GetQuestionRow, having the same fields.
func fromQuestionRow(row db.GetQuestionRow) LeadQuestion {
	return LeadQuestion{
		ID: row.ID, LeadSessionID: row.LeadSessionID, ChiefSessionID: row.ChiefSessionID,
		Body: row.Body, State: QuestionState(row.State), Proposal: row.Proposal, Answer: row.Answer, Dismissal: row.Dismissal == 1,
		AnswerSentAt: row.AnswerSentAt.Int64, WakeHeldAt: row.WakeHeldAt.Int64, CreatedAt: row.CreatedAt,
		ResolvedAt: row.ResolvedAt.Int64, NotifiedAt: row.NotifiedAt.Int64,
		Handle: row.Handle, LeadTitle: row.LeadTitle, Command: row.Command, Interactive: row.Interactive == 1,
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

func (s *service) ProposeAnswer(ctx context.Context, id int64, proposal string) error {
	return s.changeUnresolved(ctx, id, func() (int64, error) {
		return s.q.ProposeAnswer(ctx, db.ProposeAnswerParams{Proposal: proposal, ID: id})
	})
}

func (s *service) BeginAnswer(ctx context.Context, id int64, answer string, now time.Time) error {
	return s.beginAnswer(ctx, id, answer, false, now)
}

func (s *service) BeginDismissal(ctx context.Context, id int64, reason string, now time.Time) error {
	return s.beginAnswer(ctx, id, reason, true, now)
}

func (s *service) beginAnswer(ctx context.Context, id int64, text string, dismissal bool, now time.Time) error {
	return s.changeUnresolved(ctx, id, func() (int64, error) {
		return s.q.BeginAnswer(ctx, db.BeginAnswerParams{Answer: text, Dismissal: boolInt(dismissal), AnswerSentAt: millis(now), ID: id})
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
	n, err := s.q.ReturnAnswer(ctx, db.ReturnAnswerParams{ID: id, AnswerSentAt: sql.NullInt64{Int64: sentAt, Valid: true}})
	if err != nil {
		return false, fmt.Errorf("return the answer to q%d: %w", id, err)
	}
	return n == 1, nil
}

func (s *service) HoldQuestionWakes(ctx context.Context, ids []int64, now time.Time) error {
	for _, id := range ids {
		if err := s.q.HoldQuestionWake(ctx, db.HoldQuestionWakeParams{WakeHeldAt: millis(now), ID: id}); err != nil {
			return fmt.Errorf("hold wake for q%d: %w", id, err)
		}
	}
	return nil
}

// millis is t in Unix milliseconds, as the chief and lead tables store it.
func millis(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.UnixMilli(), Valid: true}
}
