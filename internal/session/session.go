package session

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/google/uuid"
	"github.com/zeebo/xxh3"
)

type TodoStatus string

const (
	TodoStatusPending    TodoStatus = "pending"
	TodoStatusInProgress TodoStatus = "in_progress"
	TodoStatusCompleted  TodoStatus = "completed"
)

// HashID returns the XXH3 hash of a session ID (UUID) as a hex string.
func HashID(id string) string {
	h := xxh3.New()
	h.WriteString(id)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// ResumeCommand is the shell command that reopens session id from any
// directory: --there switches to the session's own working directory.
func ResumeCommand(id string) string {
	return strings.Join(ResumeArgs(id), " ")
}

// ResumeArgs is ResumeCommand as arguments, for a terminal that runs it
// without a shell.
func ResumeArgs(id string) []string {
	return []string{"anvil", "--session", id, "--there"}
}

// ChiefResumeCommand reopens the chief session, which only a chief window
// may open: --chief opens the marked chief in its own working directory.
const ChiefResumeCommand = "anvil --chief"

// ChiefResumeArgs is ChiefResumeCommand as arguments.
func ChiefResumeArgs() []string { return strings.Fields(ChiefResumeCommand) }

type Todo struct {
	Content    string     `json:"content"`
	Status     TodoStatus `json:"status"`
	ActiveForm string     `json:"active_form"`
}

// HasIncompleteTodos returns true if there are any non-completed todos.
func HasIncompleteTodos(todos []Todo) bool {
	for _, todo := range todos {
		if todo.Status != TodoStatusCompleted {
			return true
		}
	}
	return false
}

type Session struct {
	ID               string
	ParentSessionID  string
	Title            string
	TitleIsCustom    bool
	MessageCount     int64
	PromptTokens     int64
	CompletionTokens int64
	LeafMessageID    string
	WorkingDir       string
	EstimatedUsage   bool
	SummaryMessageID string
	Cost             float64
	Todos            []Todo
	Pinned           bool
	PinNote          string
	CreatedAt        int64
	UpdatedAt        int64
}

// Conversational reports whether the user talks to this session directly:
// a top-level session. A subagent's session isn't; its conversation is its
// parent's.
func (s Session) Conversational() bool {
	return s.ParentSessionID == ""
}

// MaxPinNoteLen is the maximum length of a pin note in runes.
const MaxPinNoteLen = 200

// sanitizePinNote flattens newlines to spaces, trims space, and caps the
// note at MaxPinNoteLen runes.
func sanitizePinNote(note string) string {
	note = strings.ReplaceAll(note, "\r\n", " ")
	note = strings.ReplaceAll(note, "\n", " ")
	note = strings.ReplaceAll(note, "\r", " ")
	note = strings.TrimSpace(note)
	runes := []rune(note)
	if len(runes) > MaxPinNoteLen {
		note = string(runes[:MaxPinNoteLen])
	}
	return note
}

type Service interface {
	pubsub.Subscriber[Session]
	Leads
	// UsageSummary sums the cost of the steps that finished in [fromMs,
	// toMs) by chief and lead, for chiefSessionID alone unless it's "".
	// It fails with ErrUsageRange unless fromMs is before toMs.
	UsageSummary(ctx context.Context, fromMs, toMs int64, chiefSessionID string) (UsageSummary, error)
	Create(ctx context.Context, title, workingDir string) (Session, error)
	CreateTitleSession(ctx context.Context, parentSessionID string) (Session, error)
	CreateTaskSession(ctx context.Context, toolCallID, parentSessionID, title string) (Session, error)
	Get(ctx context.Context, id string) (Session, error)
	GetLast(ctx context.Context, workingDir string) (Session, error)
	GetLastGlobal(ctx context.Context) (Session, error)
	List(ctx context.Context, workingDir string) ([]Session, error)
	// Save writes the session's title, token counters and todos. It never
	// writes Cost: cost only grows, through AddCost, UpdateTitleAndUsage
	// and RollUpChildCost, so a stale copy can't undo cost another writer
	// added.
	Save(ctx context.Context, session Session) (Session, error)
	// SetWorkingDir moves session id to workingDir.
	SetWorkingDir(ctx context.Context, id, workingDir string) (Session, error)
	// AddCost adds delta to the session's cost.
	AddCost(ctx context.Context, id string, delta float64) error
	UpdateTitleAndUsage(ctx context.Context, sessionID, title string, titleIsCustom bool, promptTokens, completionTokens int64, cost float64) error
	Rename(ctx context.Context, id string, title string, titleIsCustom bool) error
	SetPin(ctx context.Context, id string, pinned bool, note string) error
	ListPinned(ctx context.Context) ([]Session, error)
	MoveLeaf(ctx context.Context, sessionID, leafMessageID string) error
	// Refresh publishes the session as stored, for changes made to it
	// outside this service, such as a message store moving its leaf.
	Refresh(ctx context.Context, sessionID string) error
	Delete(ctx context.Context, id string) error

	// Agent tool session management
	CreateAgentToolSessionID(messageID, toolCallID string) string
	ParseAgentToolSessionID(sessionID string) (messageID string, toolCallID string, ok bool)
	IsAgentToolSession(sessionID string) bool

	// Subagent identity and task call links.
	CreateSubagent(ctx context.Context, sub Subagent) (Subagent, error)
	GetSubagentByHandle(ctx context.Context, parentID, handle string) (Subagent, error)
	GetSubagent(ctx context.Context, sessionID string) (Subagent, error)
	CreateSubagentCall(ctx context.Context, call SubagentCall) error
	GetSubagentCall(ctx context.Context, id string) (SubagentCall, error)
	// ListSubagentCallResults returns the notices of sessionID's ended
	// background calls, oldest first.
	ListSubagentCallResults(ctx context.Context, sessionID string) ([]string, error)
	// ListSubagentCalls returns the task calls that ran in sessionID,
	// oldest first.
	ListSubagentCalls(ctx context.Context, sessionID string) ([]SubagentCall, error)
	// ListSubagentCallsByID returns the stored calls among ids, in no
	// order; an unknown ID is left out.
	ListSubagentCallsByID(ctx context.Context, ids []string) ([]SubagentCall, error)
	FinishSubagentCall(ctx context.Context, id string) error
	// EndBackgroundSubagentCall records how the background call id ended
	// and its notice, only while instanceID is running it. It reports
	// whether it did.
	EndBackgroundSubagentCall(ctx context.Context, id, instanceID string, state SubagentCallState, result string) (bool, error)
	// TakeOverBackgroundSubagentCall moves the running background call id
	// from the instance from to the one to, reporting whether it did.
	TakeOverBackgroundSubagentCall(ctx context.Context, id, from string, to SubagentCall) (bool, error)
	// ClaimSubagentNotices marks, in tx, the notices of the finished
	// background calls ids as delivered at at, and returns those no one
	// had delivered.
	ClaimSubagentNotices(ctx context.Context, tx *sql.Tx, ids []string, at time.Time) ([]string, error)
	// ListPendingBackgroundCalls returns every background call still
	// running or whose notice hasn't reached its parent, oldest first.
	ListPendingBackgroundCalls(ctx context.Context) ([]BackgroundCall, error)
	// SetSubagentCallStart records messageID, the tool message holding the
	// result of the background call callID, as where the call started in
	// sessionID. A call with no background row records nothing.
	SetSubagentCallStart(ctx context.Context, sessionID, callID, messageID string) error
	// SetBackgroundJobStart records messageID as where sessionID's job
	// jobID started. A job sessionID doesn't own, or that isn't stored,
	// records nothing.
	SetBackgroundJobStart(ctx context.Context, sessionID, jobID, messageID string) error
	// PendingStarts returns the starts the session recorded, keyed by call
	// ID or job ID, leaving out calls whose notice has reached it.
	PendingStarts(ctx context.Context, sessionID string) (map[string]string, error)
	RollUpChildCost(ctx context.Context, childID, callID string) error
}

type service struct {
	*pubsub.Broker[Session]
	db *sql.DB
	q  *db.Queries

	// Estimated usage stays in memory so fetch-modify-save paths (e.g.,
	// updating todos or parent-session cost) do not rebuild a session from
	// SQLite and incorrectly clear the UI "~" marker.
	estimatedUsageMu sync.RWMutex
	estimatedUsage   map[string]bool

	jobLogDir string
}

func (s *service) Create(ctx context.Context, title, workingDir string) (Session, error) {
	dbSession, err := s.q.CreateSession(ctx, db.CreateSessionParams{
		ID:         uuid.New().String(),
		Title:      title,
		WorkingDir: workingDir,
	})
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.Publish(pubsub.CreatedEvent, session)
	return session, nil
}

func (s *service) CreateTaskSession(ctx context.Context, toolCallID, parentSessionID, title string) (Session, error) {
	// Inherit working_dir from the parent session.
	parent, err := s.q.GetSessionByID(ctx, parentSessionID)
	if err != nil {
		return Session{}, fmt.Errorf("looking up parent session: %w", err)
	}
	dbSession, err := s.q.CreateSession(ctx, db.CreateSessionParams{
		ID:              toolCallID,
		ParentSessionID: sql.NullString{String: parentSessionID, Valid: true},
		Title:           title,
		WorkingDir:      parent.WorkingDir,
	})
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.Publish(pubsub.CreatedEvent, session)
	return session, nil
}

func (s *service) CreateTitleSession(ctx context.Context, parentSessionID string) (Session, error) {
	// Inherit working_dir from the parent session.
	parent, err := s.q.GetSessionByID(ctx, parentSessionID)
	if err != nil {
		return Session{}, fmt.Errorf("looking up parent session: %w", err)
	}
	dbSession, err := s.q.CreateSession(ctx, db.CreateSessionParams{
		ID:              "title-" + parentSessionID,
		ParentSessionID: sql.NullString{String: parentSessionID, Valid: true},
		Title:           "Generate a title",
		WorkingDir:      parent.WorkingDir,
	})
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.Publish(pubsub.CreatedEvent, session)
	return session, nil
}

func (s *service) Delete(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	qtx := s.q.WithTx(tx)
	dbSession, err := qtx.GetSessionByID(ctx, id)
	if err != nil {
		return err
	}
	if err := deletionRefusal(ctx, qtx, dbSession.ID); err != nil {
		return err
	}
	if err = qtx.DeleteSessionMessages(ctx, dbSession.ID); err != nil {
		return fmt.Errorf("deleting session messages: %w", err)
	}
	jobKeys, err := qtx.ListBackgroundJobIDsBySession(ctx, dbSession.ID)
	if err != nil {
		return fmt.Errorf("listing session background jobs: %w", err)
	}
	if err = qtx.DeleteBackgroundJobsBySession(ctx, dbSession.ID); err != nil {
		return fmt.Errorf("deleting session background jobs: %w", err)
	}
	if err = qtx.DeleteSession(ctx, dbSession.ID); err != nil {
		return fmt.Errorf("deleting session: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("committing transaction: %w", err)
	}
	s.removeJobLogs(jobKeys)
	s.clearEstimatedUsageState(dbSession.ID)
	s.Publish(pubsub.DeletedEvent, s.fromDBItem(dbSession))
	return nil
}

func (s *service) Get(ctx context.Context, id string) (Session, error) {
	dbSession, err := s.q.GetSessionByID(ctx, id)
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.applyEstimatedUsageState(&session)
	return session, nil
}

func (s *service) GetLast(ctx context.Context, workingDir string) (Session, error) {
	dbSession, err := s.q.GetLastSessionByWorkingDir(ctx, workingDir)
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.applyEstimatedUsageState(&session)
	return session, nil
}

func (s *service) Save(ctx context.Context, session Session) (Session, error) {
	todosJSON, err := marshalTodos(session.Todos)
	if err != nil {
		return Session{}, err
	}

	dbSession, err := s.q.UpdateSession(ctx, db.UpdateSessionParams{
		ID:               session.ID,
		Title:            session.Title,
		TitleIsCustom:    boolToInt64(session.TitleIsCustom),
		PromptTokens:     session.PromptTokens,
		CompletionTokens: session.CompletionTokens,
		Todos: sql.NullString{
			String: todosJSON,
			Valid:  todosJSON != "",
		},
	})
	if err != nil {
		return Session{}, err
	}
	estimatedUsage := session.EstimatedUsage
	s.setEstimatedUsageState(session.ID, estimatedUsage)
	session = s.fromDBItem(dbSession)
	session.EstimatedUsage = estimatedUsage
	s.Publish(pubsub.UpdatedEvent, session)
	return session, nil
}

func (s *service) SetWorkingDir(ctx context.Context, id, workingDir string) (Session, error) {
	dbSession, err := s.q.UpdateSessionWorkingDir(ctx, db.UpdateSessionWorkingDirParams{ID: id, WorkingDir: workingDir})
	if err != nil {
		return Session{}, fmt.Errorf("move session %s to %s: %w", id, workingDir, err)
	}
	sess := s.fromDBItem(dbSession)
	s.applyEstimatedUsageState(&sess)
	s.Publish(pubsub.UpdatedEvent, sess)
	return sess, nil
}

// validCostDelta rejects a delta that would shrink cost or leave it
// unrepairable, since cost only grows.
func validCostDelta(delta float64) error {
	if delta < 0 || math.IsNaN(delta) || math.IsInf(delta, 0) {
		return fmt.Errorf("cost can't change by %v", delta)
	}
	return nil
}

// AddCost adds delta to the session's cost and publishes the update.
func (s *service) AddCost(ctx context.Context, id string, delta float64) error {
	if err := validCostDelta(delta); err != nil {
		return fmt.Errorf("add cost to session %s: %w", id, err)
	}
	if delta == 0 {
		return nil
	}
	n, err := s.q.AddSessionCost(ctx, db.AddSessionCostParams{Delta: delta, ID: id})
	if err != nil {
		return fmt.Errorf("add cost to session %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("add cost to session %s: %w", id, sql.ErrNoRows)
	}
	session, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	s.Publish(pubsub.UpdatedEvent, session)
	return nil
}

// UpdateTitleAndUsage updates only the title and usage fields atomically.
// This is safer than fetching, modifying, and saving the entire session.
func (s *service) UpdateTitleAndUsage(ctx context.Context, sessionID, title string, titleIsCustom bool, promptTokens, completionTokens int64, cost float64) error {
	if err := validCostDelta(cost); err != nil {
		return fmt.Errorf("update title and usage of session %s: %w", sessionID, err)
	}
	err := s.q.UpdateSessionTitleAndUsage(ctx, db.UpdateSessionTitleAndUsageParams{
		ID:               sessionID,
		Title:            title,
		TitleIsCustom:    boolToInt64(titleIsCustom),
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		Cost:             cost,
	})
	if err != nil {
		return err
	}
	session, err := s.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	s.Publish(pubsub.UpdatedEvent, session)
	return nil
}

// MoveLeaf updates the leaf_message_id for a session and publishes an
// UpdatedEvent so subscribers see the change.
func (s *service) MoveLeaf(ctx context.Context, sessionID, leafMessageID string) error {
	err := s.q.UpdateSessionLeaf(ctx, db.UpdateSessionLeafParams{
		ID:     sessionID,
		LeafID: sql.NullString{String: leafMessageID, Valid: leafMessageID != ""},
	})
	if err != nil {
		return fmt.Errorf("updating session leaf: %w", err)
	}
	session, err := s.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	s.Publish(pubsub.UpdatedEvent, session)
	return nil
}

func (s *service) Refresh(ctx context.Context, sessionID string) error {
	session, err := s.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	s.Publish(pubsub.UpdatedEvent, session)
	return nil
}

// Rename updates only the title of a session without touching updated_at or
// usage fields.
func (s *service) Rename(ctx context.Context, id string, title string, titleIsCustom bool) error {
	err := s.q.RenameSession(ctx, db.RenameSessionParams{
		ID:            id,
		Title:         title,
		TitleIsCustom: boolToInt64(titleIsCustom),
	})
	if err != nil {
		return err
	}
	session, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	s.Publish(pubsub.UpdatedEvent, session)
	return nil
}

// SetPin updates only the pin state and note of a session without touching
// updated_at or usage fields. The note is sanitized to a single line capped
// at MaxPinNoteLen runes; when unpinning, the note is cleared.
func (s *service) SetPin(ctx context.Context, id string, pinned bool, note string) error {
	if pinned {
		note = sanitizePinNote(note)
	} else {
		note = ""
	}
	err := s.q.SetSessionPin(ctx, db.SetSessionPinParams{
		ID:      id,
		Pinned:  boolToInt64(pinned),
		PinNote: note,
	})
	if err != nil {
		return err
	}
	session, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	s.Publish(pubsub.UpdatedEvent, session)
	return nil
}

// ListPinned returns all pinned top-level sessions across working dirs,
// newest first.
func (s *service) ListPinned(ctx context.Context) ([]Session, error) {
	dbSessions, err := s.q.ListPinnedSessions(ctx)
	if err != nil {
		return nil, err
	}
	sessions := make([]Session, len(dbSessions))
	for i, dbSession := range dbSessions {
		sessions[i] = s.fromDBItem(dbSession)
		s.applyEstimatedUsageState(&sessions[i])
	}
	return sessions, nil
}

func (s *service) GetLastGlobal(ctx context.Context) (Session, error) {
	dbSession, err := s.q.GetLastGlobalSession(ctx)
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.applyEstimatedUsageState(&session)
	return session, nil
}

func (s *service) List(ctx context.Context, workingDir string) ([]Session, error) {
	var dbSessions []db.Session
	var err error
	if workingDir != "" {
		dbSessions, err = s.q.ListSessionsByWorkingDir(ctx, workingDir)
	} else {
		dbSessions, err = s.q.ListAllSessions(ctx)
	}
	if err != nil {
		return nil, err
	}
	sessions := make([]Session, len(dbSessions))
	for i, dbSession := range dbSessions {
		sessions[i] = s.fromDBItem(dbSession)
		s.applyEstimatedUsageState(&sessions[i])
	}
	return sessions, nil
}

func (s *service) applyEstimatedUsageState(session *Session) {
	s.estimatedUsageMu.RLock()
	session.EstimatedUsage = s.estimatedUsage[session.ID]
	s.estimatedUsageMu.RUnlock()
}

func (s *service) setEstimatedUsageState(sessionID string, estimatedUsage bool) {
	s.estimatedUsageMu.Lock()
	defer s.estimatedUsageMu.Unlock()
	if estimatedUsage {
		s.estimatedUsage[sessionID] = true
		return
	}
	delete(s.estimatedUsage, sessionID)
}

func (s *service) clearEstimatedUsageState(sessionID string) {
	s.estimatedUsageMu.Lock()
	delete(s.estimatedUsage, sessionID)
	s.estimatedUsageMu.Unlock()
}

func (s *service) fromDBItem(item db.Session) Session {
	todos, err := unmarshalTodos(item.Todos.String)
	if err != nil {
		slog.Error("Failed to unmarshal todos", "session_id", item.ID, "error", err)
	}
	return Session{
		ID:               item.ID,
		ParentSessionID:  item.ParentSessionID.String,
		Title:            item.Title,
		TitleIsCustom:    item.TitleIsCustom != 0,
		MessageCount:     item.MessageCount,
		PromptTokens:     item.PromptTokens,
		CompletionTokens: item.CompletionTokens,
		LeafMessageID:    item.LeafMessageID.String,
		WorkingDir:       item.WorkingDir,
		Cost:             item.Cost,
		Todos:            todos,
		Pinned:           item.Pinned != 0,
		PinNote:          item.PinNote,
		CreatedAt:        item.CreatedAt,
		UpdatedAt:        item.UpdatedAt,
	}
}

func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func marshalTodos(todos []Todo) (string, error) {
	if len(todos) == 0 {
		return "", nil
	}
	data, err := json.Marshal(todos)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func unmarshalTodos(data string) ([]Todo, error) {
	if data == "" {
		return []Todo{}, nil
	}
	var todos []Todo
	if err := json.Unmarshal([]byte(data), &todos); err != nil {
		return []Todo{}, err
	}
	return todos, nil
}

// Option configures a session service.
type Option func(*service)

// WithJobLogDir sets the directory holding background job logs, which
// are removed with their session. It defaults to
// [jobstore.DefaultLogDir].
func WithJobLogDir(dir string) Option {
	return func(s *service) { s.jobLogDir = dir }
}

func NewService(q *db.Queries, conn *sql.DB, opts ...Option) Service {
	broker := pubsub.NewBroker[Session]()
	s := &service{
		Broker:         broker,
		db:             conn,
		q:              q,
		estimatedUsage: make(map[string]bool),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// removeJobLogs deletes the log files of deleted background jobs. It is
// best effort: failures are logged once.
func (s *service) removeJobLogs(keys []int64) {
	if len(keys) == 0 {
		return
	}
	dir := cmp.Or(s.jobLogDir, jobstore.DefaultLogDir())
	var firstErr error
	for _, key := range keys {
		stdoutPath, stderrPath := jobstore.LogPaths(dir, jobstore.FormatID(key))
		for _, path := range []string{stdoutPath, stderrPath} {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
				firstErr = err
			}
		}
	}
	if firstErr != nil {
		slog.Warn("Failed to remove background job logs", "error", firstErr)
	}
}

// AgentToolSessionID is the ID of the child session an agent tool call
// runs in: "messageID$$toolCallID".
func AgentToolSessionID(messageID, toolCallID string) string {
	return fmt.Sprintf("%s$$%s", messageID, toolCallID)
}

// ParseAgentToolSessionID splits an ID made by AgentToolSessionID. ok is
// false for any other ID.
func ParseAgentToolSessionID(id string) (messageID, toolCallID string, ok bool) {
	parts := strings.Split(id, "$$")
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// CreateAgentToolSessionID creates a session ID for agent tool sessions using the format "messageID$$toolCallID".
func (s *service) CreateAgentToolSessionID(messageID, toolCallID string) string {
	return AgentToolSessionID(messageID, toolCallID)
}

// ParseAgentToolSessionID parses an agent tool session ID into its components.
func (s *service) ParseAgentToolSessionID(sessionID string) (messageID string, toolCallID string, ok bool) {
	return ParseAgentToolSessionID(sessionID)
}

// IsAgentToolSession checks if a session ID follows the agent tool session format.
func (s *service) IsAgentToolSession(sessionID string) bool {
	_, _, ok := s.ParseAgentToolSessionID(sessionID)
	return ok
}

// InDir reports whether the session's working directory is dir, an
// absolute path with symlinks resolved. Sessions store the directory as
// their process saw it, which may run through a symlink.
func (s Session) InDir(dir string) bool {
	workingDir := filepath.Clean(s.WorkingDir)
	if resolved, err := filepath.EvalSymlinks(workingDir); err == nil {
		workingDir = resolved
	}
	return workingDir == dir
}
