package message

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/google/uuid"
)

// defaultUpdateDebounce is the default debounce window for [Service.Update].
// Streaming deltas that arrive within the window are coalesced into a
// single SQL write and a single pubsub event. Terminal updates
// (finish/error/cancel/tool-call structural changes) bypass the
// debounce and flush synchronously.
const defaultUpdateDebounce = 33 * time.Millisecond

type CreateMessageParams struct {
	Role            MessageRole
	Parts           []ContentPart
	Model           string
	Provider        string
	ParentMessageID string
	MessageType     MessageType
}

// Service is the public interface to the message store.
//
// [Service.Update] is eventually consistent: it accepts new state into
// an in-memory buffer and writes it to SQLite plus publishes a
// [pubsub.UpdatedEvent] on the next debounce tick (default
// [defaultUpdateDebounce]) or on the next terminal-state update,
// whichever comes first. Terminal-state updates — those that finish
// the message, add or finish a tool call, or end a reasoning section —
// flush synchronously before [Service.Update] returns.
//
// Callers that need stronger ordering (e.g. tests, shutdown,
// session-switch reads) must use [Service.Flush] or [Service.FlushAll]
// before reading via [Service.Get] / [Service.List]. Without an
// explicit flush, a read can race the debounce timer and miss the
// most recent in-memory state.
type Service interface {
	pubsub.Subscriber[Message]
	Create(ctx context.Context, sessionID string, params CreateMessageParams) (Message, error)
	// CreateAtLeaf creates the message only if the session's leaf is
	// still leaf, checked in the same transaction, and returns
	// ErrLeafMoved otherwise.
	CreateAtLeaf(ctx context.Context, sessionID, leaf string, params CreateMessageParams) (Message, error)
	// DeleteChildless deletes a message that has no children, and moves
	// the session's leaf to its parent if the message was the leaf, in
	// one transaction. It returns ErrHasChildren otherwise.
	DeleteChildless(ctx context.Context, sessionID, id string) error
	// AppendToLeaf creates the message as a child of the session's current
	// leaf, read in the same transaction, whatever params.ParentMessageID
	// says.
	AppendToLeaf(ctx context.Context, sessionID string, params CreateMessageParams) (Message, error)
	// CreateClaimed runs claim in the transaction that creates the
	// message, and stores the parts it returns as the message's. When
	// claim returns no parts, or fails, the transaction rolls back and
	// nothing is created; no parts returns ErrNothingClaimed.
	CreateClaimed(ctx context.Context, sessionID string, params CreateMessageParams, claim ClaimFunc) (Message, error)
	// CreateClaimedAtLeaf is CreateClaimed under leaf, only if the
	// session's leaf is still leaf, checked in the same transaction; it
	// returns ErrLeafMoved otherwise, and the claim rolls back.
	CreateClaimedAtLeaf(ctx context.Context, sessionID, leaf string, params CreateMessageParams, claim ClaimFunc) (Message, error)
	Update(ctx context.Context, message Message) error
	Get(ctx context.Context, id string) (Message, error)
	List(ctx context.Context, sessionID string) ([]Message, error)
	// ListNewest returns the newest limit messages of sessionID, oldest
	// first, and how many older ones it left out.
	ListNewest(ctx context.Context, sessionID string, limit int64) (msgs []Message, skipped int, err error)
	// ListByType returns the session's messages of type typ, oldest
	// first.
	ListByType(ctx context.Context, sessionID string, typ MessageType) ([]Message, error)
	ListUserMessages(ctx context.Context, sessionID string) ([]Message, error)
	ListUserMessagesByWorkingDir(ctx context.Context, workingDir string) ([]Message, error)
	Delete(ctx context.Context, id string) error
	DeleteSessionMessages(ctx context.Context, sessionID string) error
	GetBranchPath(ctx context.Context, leafMessageID string) ([]Message, error)
	GetBranchPathTail(ctx context.Context, leafMessageID string, limit int64) ([]Message, error)
	// GetBranchPathIDs returns the IDs of the branch ending at
	// leafMessageID, oldest first, without loading the messages.
	GetBranchPathIDs(ctx context.Context, leafMessageID string) ([]string, error)
	GetChildren(ctx context.Context, messageID string) ([]Message, error)
	GetAllSessionMessages(ctx context.Context, sessionID string) ([]Message, error)

	// Flush synchronously drains any pending debounced state for the
	// given message ID, performs the SQL write, and publishes the
	// resulting [pubsub.UpdatedEvent]. Idempotent; cheap no-op if no
	// updates are pending. Use this before any read that must observe
	// the latest [Service.Update].
	Flush(ctx context.Context, id string) error

	// FlushAll synchronously drains pending debounced state for every
	// message known to the service. Intended for shutdown and
	// session-switch paths.
	FlushAll(ctx context.Context) error
}

// pendingState holds the in-memory coalescing buffer for a single
// message ID. All fields except where noted are guarded by
// service.mu. The flushing flag serializes concurrent flushers for
// the same ID so SQL writes never reorder.
type pendingState struct {
	// latest is the most recent [Message] passed to [Service.Update]
	// that has not yet been flushed.
	latest Message

	// dirty is true when latest contains state that has not been
	// written to SQL since the last successful flush.
	dirty bool

	// flushing is true while a goroutine is performing the SQL write
	// for this ID. New updates are still accepted (and re-mark dirty)
	// but other flushers must back off.
	flushing bool

	// timer is the active debounce timer, or nil if no flush is
	// scheduled. beginFlush stops and clears it whenever a flush claims
	// the buffer, so the next delta schedules a fresh one.
	timer *time.Timer

	// baseline is the projection of the snapshot most recently
	// written to SQL that terminal-state detection needs. Used as the
	// baseline for [shouldFlushNow].
	baseline flushBaseline

	// hasFlushed is false until the first successful write for this
	// ID; until then baseline is the zero value and must not be
	// treated as a real prior state.
	hasFlushed bool
}

// flushBaseline is the compact projection of a flushed [Message] that
// [shouldFlushNow] compares against. Pending state lives for as long
// as the process does, so it retains this instead of the whole
// Message: a finished stream would otherwise pin its parts — reasoning
// text, tool inputs, tool results — on the heap forever.
type flushBaseline struct {
	toolCalls           []toolCallBaseline
	reasoningFinishedAt int64
}

// toolCallBaseline is the part of a flushed [ToolCall] that
// [shouldFlushNow] compares against.
type toolCallBaseline struct {
	finished  bool
	startedAt int64
}

// newFlushBaseline projects the fields [shouldFlushNow] reads out of a
// flushed message.
func newFlushBaseline(m *Message) flushBaseline {
	calls := m.ToolCalls()
	baselines := make([]toolCallBaseline, len(calls))
	for i, c := range calls {
		baselines[i] = toolCallBaseline{finished: c.Finished, startedAt: c.StartedAt}
	}
	return flushBaseline{
		toolCalls:           baselines,
		reasoningFinishedAt: m.ReasoningContent().FinishedAt,
	}
}

// isTerminal reports whether next is a structural change against the
// last flushed snapshot. See [shouldFlushNow].
func (p *pendingState) isTerminal(next *Message) bool {
	var prev *flushBaseline
	if p.hasFlushed {
		prev = &p.baseline
	}
	return shouldFlushNow(prev, next)
}

// beginFlush claims the buffered snapshot for a SQL write, cancelling
// any scheduled flush. It reports whether the snapshot is terminal,
// judged now because that compares against what is on disk before the
// write. The caller must hold service.mu and finish with endFlush.
func (p *pendingState) beginFlush() (Message, bool) {
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	snap := p.latest
	terminal := p.isTerminal(&snap)
	p.flushing = true
	p.dirty = false
	return snap, terminal
}

// endFlush records the outcome of the write of snap started by
// beginFlush. A failed write stays dirty so the next flush retries it.
// It reports whether the entry is done and can be pruned: the write
// landed, the message is finished, and no Update re-dirtied the entry
// during the write. Unfinished entries are kept as the baseline that
// stops later deltas from looking structural again. The caller must
// hold service.mu.
func (p *pendingState) endFlush(snap Message, err error) bool {
	p.flushing = false
	if err != nil {
		p.dirty = true
		return false
	}
	p.baseline = newFlushBaseline(&snap)
	p.hasFlushed = true
	return snap.IsFinished() && !p.dirty
}

type service struct {
	*pubsub.Broker[Message]
	// revision numbers every published snapshot; see [Message.Revision].
	revision atomic.Uint64
	conn     *sql.DB
	q        db.Querier
	debounce time.Duration
	// branchPage is how many IDs one query of a branch reads.
	branchPage int64

	mu      sync.Mutex
	pending map[string]*pendingState
}

// ServiceOption configures a [Service] at construction.
type ServiceOption func(*service)

// WithDebounce overrides the debounce window for [Service.Update]. A
// zero or negative value disables debouncing entirely (every update
// flushes synchronously). Intended primarily for tests.
func WithDebounce(d time.Duration) ServiceOption {
	return func(s *service) {
		s.debounce = d
	}
}

// WithConn sets the *sql.DB connection used for transaction support
// (e.g. atomic create + leaf advance).
func WithConn(conn *sql.DB) ServiceOption {
	return func(s *service) {
		s.conn = conn
	}
}

func NewService(q db.Querier, opts ...ServiceOption) Service {
	s := &service{
		Broker:     pubsub.NewBroker[Message](),
		q:          q,
		debounce:   defaultUpdateDebounce,
		branchPage: branchPathPage,
		pending:    make(map[string]*pendingState),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *service) Delete(ctx context.Context, id string) error {
	message, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	err = s.q.DeleteMessage(ctx, message.ID)
	if err != nil {
		return err
	}
	s.forget(id)
	// Clone the message before publishing to avoid race conditions with
	// concurrent modifications to the Parts slice.
	deleted := message.Clone()
	deleted.Revision = s.revision.Add(1)
	s.Publish(pubsub.DeletedEvent, deleted)
	return nil
}

// ErrHasChildren means DeleteChildless found the message has children.
var ErrHasChildren = errors.New("message has children")

func (s *service) DeleteChildless(ctx context.Context, sessionID, id string) error {
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	qtx := db.New(tx)
	children, err := qtx.GetMessageChildren(ctx, sql.NullString{String: id, Valid: true})
	if err != nil {
		return fmt.Errorf("get children of %s: %w", id, err)
	}
	if len(children) > 0 {
		return ErrHasChildren
	}
	dbMessage, err := qtx.GetMessage(ctx, id)
	if err != nil {
		return fmt.Errorf("get message %s: %w", id, err)
	}
	if dbMessage.SessionID != sessionID {
		return fmt.Errorf("delete message %s: belongs to session %s, not %s", id, dbMessage.SessionID, sessionID)
	}
	sess, err := qtx.GetSessionByID(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("get session %s: %w", sessionID, err)
	}
	if sess.LeafMessageID.String == id {
		err = qtx.UpdateSessionLeaf(ctx, db.UpdateSessionLeafParams{ID: sessionID, LeafID: dbMessage.ParentMessageID})
		if err != nil {
			return fmt.Errorf("move leaf: %w", err)
		}
	}
	err = qtx.DeleteMessage(ctx, id)
	if err != nil {
		return fmt.Errorf("delete message %s: %w", id, err)
	}
	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("committing transaction: %w", err)
	}
	message, err := s.fromDBItem(dbMessage)
	if err != nil {
		return err
	}
	s.forget(id)
	deleted := message.Clone()
	deleted.Revision = s.revision.Add(1)
	s.Publish(pubsub.DeletedEvent, deleted)
	return nil
}

// forget drops any pending coalesced state for a deleted message, so it
// is never flushed back over the deleted row.
func (s *service) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pending[id]; ok {
		if p.timer != nil {
			p.timer.Stop()
		}
		delete(s.pending, id)
	}
}

// ErrLeafMoved means CreateAtLeaf found the session's leaf had moved.
var ErrLeafMoved = errors.New("session leaf moved")

// ErrNothingClaimed means CreateClaimed's claim returned nothing to store.
var ErrNothingClaimed = errors.New("nothing claimed")

// ClaimFunc claims, in tx, what a message created by CreateClaimed
// reports, and returns its parts.
type ClaimFunc func(ctx context.Context, tx *sql.Tx) ([]ContentPart, error)

// leafRule says how create treats the session's leaf before inserting.
type leafRule int

const (
	// leafAny inserts under params.ParentMessageID whatever the leaf is.
	leafAny leafRule = iota
	// leafMustBeParent inserts only if the leaf is params.ParentMessageID.
	leafMustBeParent
	// leafIsParent inserts under the leaf, ignoring params.ParentMessageID.
	leafIsParent
)

func (s *service) Create(ctx context.Context, sessionID string, params CreateMessageParams) (Message, error) {
	return s.create(ctx, sessionID, leafAny, params, nil)
}

func (s *service) CreateAtLeaf(ctx context.Context, sessionID, leaf string, params CreateMessageParams) (Message, error) {
	params.ParentMessageID = leaf
	return s.create(ctx, sessionID, leafMustBeParent, params, nil)
}

func (s *service) AppendToLeaf(ctx context.Context, sessionID string, params CreateMessageParams) (Message, error) {
	return s.create(ctx, sessionID, leafIsParent, params, nil)
}

func (s *service) CreateClaimed(ctx context.Context, sessionID string, params CreateMessageParams, claim ClaimFunc) (Message, error) {
	return s.create(ctx, sessionID, leafAny, params, claim)
}

func (s *service) CreateClaimedAtLeaf(ctx context.Context, sessionID, leaf string, params CreateMessageParams, claim ClaimFunc) (Message, error) {
	params.ParentMessageID = leaf
	return s.create(ctx, sessionID, leafMustBeParent, params, claim)
}

// create inserts the message and advances the session's leaf to it,
// first checking or reading the leaf in the same transaction as rule
// says. A claim, when set, runs first in that transaction and supplies
// the parts.
func (s *service) create(ctx context.Context, sessionID string, rule leafRule, params CreateMessageParams, claim ClaimFunc) (Message, error) {
	// Atomically create the message and advance the session's leaf
	// pointer within a transaction. This ensures the leaf always
	// tracks the latest message, including root messages (the first
	// message in a session which has no parent).
	var dbMessage db.Message
	tx, txErr := s.conn.BeginTx(ctx, nil)
	if txErr != nil {
		return Message{}, fmt.Errorf("beginning transaction: %w", txErr)
	}
	defer tx.Rollback() //nolint:errcheck

	if claim != nil {
		parts, err := claim(ctx, tx)
		if err != nil {
			return Message{}, err
		}
		if len(parts) == 0 {
			return Message{}, ErrNothingClaimed
		}
		params.Parts = parts
	}
	if params.Role != Assistant && (params.MessageType == "" || params.MessageType == MessageTypeMessage) {
		params.Parts = append(params.Parts, Finish{
			Reason: "stop",
		})
	}
	partsJSON, err := marshalParts(params.Parts)
	if err != nil {
		return Message{}, err
	}
	msgType := string(params.MessageType)
	if msgType == "" {
		msgType = string(MessageTypeMessage)
	}

	msgID := uuid.New().String()
	createParams := db.CreateMessageParams{
		ID:              msgID,
		SessionID:       sessionID,
		Role:            string(params.Role),
		Parts:           string(partsJSON),
		Model:           sql.NullString{String: string(params.Model), Valid: true},
		Provider:        sql.NullString{String: params.Provider, Valid: params.Provider != ""},
		ParentMessageID: sql.NullString{String: params.ParentMessageID, Valid: params.ParentMessageID != ""},
		MessageType:     msgType,
	}

	qtx := db.New(tx)
	if rule != leafAny {
		sess, err := qtx.GetSessionByID(ctx, sessionID)
		if err != nil {
			return Message{}, fmt.Errorf("get session %s: %w", sessionID, err)
		}
		if rule == leafMustBeParent && sess.LeafMessageID.String != params.ParentMessageID {
			return Message{}, ErrLeafMoved
		}
		if rule == leafIsParent {
			createParams.ParentMessageID = sess.LeafMessageID
		}
	}
	dbMessage, err = qtx.CreateMessage(ctx, createParams)
	if err != nil {
		return Message{}, err
	}
	err = qtx.UpdateSessionLeaf(ctx, db.UpdateSessionLeafParams{
		ID:     sessionID,
		LeafID: sql.NullString{String: dbMessage.ID, Valid: true},
	})
	if err != nil {
		return Message{}, fmt.Errorf("advancing leaf: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return Message{}, fmt.Errorf("committing transaction: %w", err)
	}

	message, err := s.fromDBItem(dbMessage)
	if err != nil {
		return Message{}, err
	}
	// Clone the message before publishing to avoid race conditions with
	// concurrent modifications to the Parts slice.
	published := message.Clone()
	published.Revision = s.revision.Add(1)
	s.Publish(pubsub.CreatedEvent, published)
	return message, nil
}

func (s *service) DeleteSessionMessages(ctx context.Context, sessionID string) error {
	messages, err := s.List(ctx, sessionID)
	if err != nil {
		return err
	}
	for _, message := range messages {
		if message.SessionID == sessionID {
			err = s.Delete(ctx, message.ID)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// Update accepts a new state for a message and either flushes
// synchronously (terminal updates, debounce <= 0) or buffers it until
// the next debounce tick. See [Service] for the contract.
func (s *service) Update(ctx context.Context, msg Message) error {
	cloned := msg.Clone()

	// Zero or negative debounce: flush every update synchronously. This
	// preserves the pre-coalescing behaviour for tests and any caller
	// that explicitly opted out via [WithDebounce].
	if s.debounce <= 0 {
		s.mu.Lock()
		p, ok := s.pending[msg.ID]
		if !ok {
			p = &pendingState{}
			s.pending[msg.ID] = p
		}
		p.latest = cloned
		p.dirty = true
		s.mu.Unlock()
		return s.flushOne(ctx, msg.ID, true)
	}

	s.mu.Lock()
	p, ok := s.pending[msg.ID]
	if !ok {
		p = &pendingState{}
		s.pending[msg.ID] = p
	}
	p.latest = cloned
	p.dirty = true

	terminal := p.isTerminal(&cloned)

	if terminal {
		if p.timer != nil {
			p.timer.Stop()
			p.timer = nil
		}
		s.mu.Unlock()
		return s.flushOne(ctx, msg.ID, true)
	}

	// Debounce: schedule a single flush per pending state. If a flush
	// is already running we let it finish; the trailing dirty bit will
	// be picked up by the next Update or by Flush.
	if p.timer == nil && !p.flushing {
		id := msg.ID
		p.timer = time.AfterFunc(s.debounce, func() {
			// Detached from caller ctx so a cancelled stream context
			// does not strand the buffered write.
			_ = s.flushOne(context.Background(), id, false)
		})
	}
	s.mu.Unlock()
	return nil
}

// Flush implements [Service.Flush].
func (s *service) Flush(ctx context.Context, id string) error {
	return s.flushOne(ctx, id, true)
}

// FlushAll implements [Service.FlushAll]. It snapshots every ID with
// outstanding work — either dirty buffered state or a flush already in
// flight — then drains each one. Picking up in-flight IDs ensures
// FlushAll cannot return while a timer-fired write is still mid-SQL,
// which is what shutdown and session-switch callers rely on.
func (s *service) FlushAll(ctx context.Context) error {
	s.mu.Lock()
	ids := make([]string, 0, len(s.pending))
	for id, p := range s.pending {
		if p.dirty || p.flushing {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	var firstErr error
	for _, id := range ids {
		if err := s.flushOne(ctx, id, true); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// PendingCount returns the number of entries in the pending map.
// Exported for testing only.
func (s *service) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

// flushOne drains a single message ID. When syncCaller is true the
// caller is willing to wait through a concurrent in-flight flush so
// that, on return, the flushed state equals latest at the moment of
// return.
// When false (timer-fired path) we bail if another flusher is already
// running; that flusher will pick up the trailing dirty bit.
//
// Order matters: a sync caller must wait for any in-flight flush to
// drain even when the buffer is currently clean — that in-flight
// write has not yet updated the SQL row, so returning early would
// violate the contract that on success the flushed state reflects the
// most recent state.
func (s *service) flushOne(ctx context.Context, id string, syncCaller bool) error {
	for {
		s.mu.Lock()
		p, ok := s.pending[id]
		if !ok {
			s.mu.Unlock()
			return nil
		}
		if p.flushing {
			if !syncCaller {
				s.mu.Unlock()
				return nil
			}
			s.mu.Unlock()
			// Brief yield; in-flight write should land in <1ms typical.
			time.Sleep(time.Millisecond)
			continue
		}
		if !p.dirty {
			s.mu.Unlock()
			return nil
		}

		snap, isTerminal := p.beginFlush()
		snap.Revision = s.revision.Add(1)
		s.mu.Unlock()

		err := s.write(ctx, snap)

		s.mu.Lock()
		if p.endFlush(snap, err) {
			delete(s.pending, id)
		}
		// If a delta arrived during the SQL write and we are a sync
		// caller, the user expects that delta to land too.
		wasDirty := p.dirty
		if !wasDirty {
			// Nothing left to write, so drop the snapshot. Entries
			// survive non-terminal flushes and streams that never
			// reach a terminal flush; holding latest here would pin
			// those messages' parts on the heap.
			p.latest = Message{}
		}
		s.mu.Unlock()

		if err != nil {
			return err
		}

		// Terminal events — message finished, tool call added,
		// finished or started, reasoning ended — use the bounded
		// must-deliver path so they never get dropped under channel
		// contention.
		if isTerminal {
			s.PublishMustDeliver(ctx, pubsub.UpdatedEvent, snap)
		} else {
			s.Publish(pubsub.UpdatedEvent, snap)
		}

		if wasDirty && syncCaller {
			continue
		}
		return nil
	}
}

// write performs the unguarded SQL write + UpdatedAt stamp. Caller
// owns publishing.
func (s *service) write(ctx context.Context, msg Message) error {
	parts, err := marshalParts(msg.Parts)
	if err != nil {
		return err
	}
	finishedAt := sql.NullInt64{}
	if f := msg.FinishPart(); f != nil {
		finishedAt.Int64 = f.Time
		finishedAt.Valid = true
	}
	if err := s.q.UpdateMessage(ctx, db.UpdateMessageParams{
		ID:         msg.ID,
		Parts:      string(parts),
		FinishedAt: finishedAt,
	}); err != nil {
		return err
	}
	return nil
}

// shouldFlushNow returns true when next represents a structural
// change that must not be silently coalesced: the message just
// finished, the tool-call set grew, a tool call transitioned to
// finished, a tool call's start time changed, or reasoning just
// finished. prev is the last-flushed snapshot (or nil if no write has
// landed yet).
func shouldFlushNow(prev *flushBaseline, next *Message) bool {
	if next.IsFinished() {
		return true
	}

	var prevCalls []toolCallBaseline
	var prevReasoningFinishedAt int64
	if prev != nil {
		prevCalls = prev.toolCalls
		prevReasoningFinishedAt = prev.reasoningFinishedAt
	}
	nextCalls := next.ToolCalls()
	if len(nextCalls) != len(prevCalls) {
		return true
	}
	for i := range nextCalls {
		// Bounds-safe: lengths are equal here.
		if nextCalls[i].Finished != prevCalls[i].finished {
			return true
		}
		// The UI times a running tool from StartedAt, so a start or a
		// restart after a permission grant must not wait out the debounce.
		if nextCalls[i].StartedAt != prevCalls[i].startedAt {
			return true
		}
		// A tool call's input only matters once it has landed (Finished
		// flips true). Earlier deltas to Input are debounced with the
		// rest of the streaming state.
	}
	if next.ReasoningContent().FinishedAt > 0 && prevReasoningFinishedAt == 0 {
		return true
	}
	return false
}

func (s *service) Get(ctx context.Context, id string) (Message, error) {
	dbMessage, err := s.q.GetMessage(ctx, id)
	if err != nil {
		return Message{}, err
	}
	return s.fromDBItem(dbMessage)
}

func (s *service) ListByType(ctx context.Context, sessionID string, typ MessageType) ([]Message, error) {
	dbMessages, err := s.q.ListMessagesBySessionAndType(ctx, db.ListMessagesBySessionAndTypeParams{SessionID: sessionID, MessageType: string(typ)})
	if err != nil {
		return nil, fmt.Errorf("list %s messages of %s: %w", typ, sessionID, err)
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(dbMessage)
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) List(ctx context.Context, sessionID string) ([]Message, error) {
	dbMessages, err := s.q.ListMessagesBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(dbMessage)
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) ListNewest(ctx context.Context, sessionID string, limit int64) ([]Message, int, error) {
	rows, err := s.q.ListNewestMessagesBySession(ctx, db.ListNewestMessagesBySessionParams{SessionID: sessionID, MaxMessages: limit})
	if err != nil {
		return nil, 0, err
	}
	messages := make([]Message, len(rows))
	for i, row := range rows {
		messages[len(rows)-1-i], err = s.fromDBItem(row.Message)
		if err != nil {
			return nil, 0, err
		}
	}
	if len(rows) == 0 {
		return messages, 0, nil
	}
	return messages, int(rows[0].Total) - len(rows), nil
}

func (s *service) ListUserMessages(ctx context.Context, sessionID string) ([]Message, error) {
	dbMessages, err := s.q.ListUserMessagesBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(dbMessage)
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) ListUserMessagesByWorkingDir(ctx context.Context, workingDir string) ([]Message, error) {
	dbMessages, err := s.q.ListUserMessagesByWorkingDir(ctx, workingDir)
	if err != nil {
		return nil, err
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(dbMessage)
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) GetBranchPath(ctx context.Context, leafMessageID string) ([]Message, error) {
	dbMessages, err := s.q.GetBranchPath(ctx, leafMessageID)
	if err != nil {
		return nil, err
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(db.Message(dbMessage))
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

// branchPathPage caps how many IDs one query of a branch reads, which
// bounds the query's recursion should a branch's parents loop.
const branchPathPage = 10000

// GetBranchPathIDs reads the branch a page at a time, each from the
// parent of the last page's oldest message, so no depth cuts it short; it
// stops at a message already read, should the parents loop.
func (s *service) GetBranchPathIDs(ctx context.Context, leafMessageID string) ([]string, error) {
	var path []string
	seen := map[string]bool{}
	for next := leafMessageID; next != ""; {
		rows, err := s.q.GetBranchPathIDs(ctx, db.GetBranchPathIDsParams{LeafID: next, MaxDepth: s.branchPage})
		if err != nil {
			return nil, fmt.Errorf("get branch path IDs to %s: %w", leafMessageID, err)
		}
		next = ""
		for i, row := range slices.Backward(rows) {
			if seen[row.ID] {
				slices.Reverse(path)
				return path, nil
			}
			seen[row.ID] = true
			path = append(path, row.ID)
			if i == 0 {
				next = row.ParentMessageID.String
			}
		}
	}
	slices.Reverse(path)
	return path, nil
}

// GetBranchPathTail returns at most limit messages of the branch
// ending at leafMessageID, oldest-first. To page back, pass the oldest
// returned message's ParentMessageID as the next leaf.
func (s *service) GetBranchPathTail(ctx context.Context, leafMessageID string, limit int64) ([]Message, error) {
	dbMessages, err := s.q.GetBranchPathTail(ctx, db.GetBranchPathTailParams{
		LeafID:   leafMessageID,
		MaxDepth: limit,
	})
	if err != nil {
		return nil, err
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(db.Message(dbMessage))
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) GetChildren(ctx context.Context, messageID string) ([]Message, error) {
	dbMessages, err := s.q.GetMessageChildren(ctx, sql.NullString{String: messageID, Valid: messageID != ""})
	if err != nil {
		return nil, err
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(dbMessage)
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) GetAllSessionMessages(ctx context.Context, sessionID string) ([]Message, error) {
	dbMessages, err := s.q.GetAllSessionMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		messages[i], err = s.fromDBItem(dbMessage)
		if err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) fromDBItem(item db.Message) (Message, error) {
	parts, err := unmarshalParts([]byte(item.Parts))
	if err != nil {
		return Message{}, err
	}
	return Message{
		ID:              item.ID,
		SessionID:       item.SessionID,
		Role:            MessageRole(item.Role),
		Parts:           parts,
		Model:           item.Model.String,
		Provider:        item.Provider.String,
		ParentMessageID: item.ParentMessageID.String,
		MessageType:     MessageType(item.MessageType),
		CreatedAt:       item.CreatedAt,
		UpdatedAt:       item.UpdatedAt,
	}, nil
}

type partType string

const (
	reasoningType           partType = "reasoning"
	textType                partType = "text"
	imageURLType            partType = "image_url"
	binaryType              partType = "binary"
	toolCallType            partType = "tool_call"
	toolResultType          partType = "tool_result"
	finishType              partType = "finish"
	compactionType          partType = "compaction"
	branchSummaryType       partType = "branch_summary"
	labelType               partType = "label"
	modelChangeType         partType = "model_change"
	thinkingLevelChangeType partType = "thinking_level_change"
	mcpToggleType           partType = "mcp_toggle"
	workflowRunType         partType = "workflow_run"
	injectionType           partType = "injection"
	noticeSourcesType       partType = "notice_sources"
)

type partWrapper struct {
	Type partType    `json:"type"`
	Data ContentPart `json:"data"`
}

func marshalParts(parts []ContentPart) ([]byte, error) {
	wrappedParts := make([]partWrapper, len(parts))

	for i, part := range parts {
		var typ partType

		switch part.(type) {
		case ReasoningContent:
			typ = reasoningType
		case TextContent:
			typ = textType
		case ImageURLContent:
			typ = imageURLType
		case BinaryContent:
			typ = binaryType
		case ToolCall:
			typ = toolCallType
		case ToolResult:
			typ = toolResultType
		case Finish:
			typ = finishType
		case CompactionContent:
			typ = compactionType
		case BranchSummaryContent:
			typ = branchSummaryType
		case LabelContent:
			typ = labelType
		case ModelChangeContent:
			typ = modelChangeType
		case ThinkingLevelChangeContent:
			typ = thinkingLevelChangeType
		case MCPToggleContent:
			typ = mcpToggleType
		case WorkflowRunContent:
			typ = workflowRunType
		case InjectionContent:
			typ = injectionType
		case NoticeSourcesContent:
			typ = noticeSourcesType
		default:
			return nil, fmt.Errorf("unknown part type: %T", part)
		}

		wrappedParts[i] = partWrapper{
			Type: typ,
			Data: part,
		}
	}
	return json.Marshal(wrappedParts)
}

// rawPartWrapper is [partWrapper] for decoding: the payload stays encoded
// until the type tag says what to decode it into.
type rawPartWrapper struct {
	Type partType        `json:"type"`
	Data json.RawMessage `json:"data"`
}

// partDecoders decodes the data of each stored part type.
var partDecoders = map[partType]func(json.RawMessage) (ContentPart, error){
	reasoningType:           decodePart[ReasoningContent],
	textType:                decodePart[TextContent],
	imageURLType:            decodePart[ImageURLContent],
	binaryType:              decodePart[BinaryContent],
	toolCallType:            decodePart[ToolCall],
	toolResultType:          decodePart[ToolResult],
	finishType:              decodePart[Finish],
	compactionType:          decodePart[CompactionContent],
	branchSummaryType:       decodePart[BranchSummaryContent],
	labelType:               decodePart[LabelContent],
	modelChangeType:         decodePart[ModelChangeContent],
	thinkingLevelChangeType: decodePart[ThinkingLevelChangeContent],
	mcpToggleType:           decodePart[MCPToggleContent],
	workflowRunType:         decodePart[WorkflowRunContent],
	injectionType:           decodePart[InjectionContent],
	noticeSourcesType:       decodePart[NoticeSourcesContent],
}

func decodePart[T ContentPart](data json.RawMessage) (ContentPart, error) {
	var part T
	if err := json.Unmarshal(data, &part); err != nil {
		return nil, err
	}
	return part, nil
}

func unmarshalParts(data []byte) ([]ContentPart, error) {
	// One pass gets every type tag and its still-encoded payload. Splitting
	// into []json.RawMessage first would walk the same bytes twice.
	var wrapped []rawPartWrapper
	if err := json.Unmarshal(data, &wrapped); err != nil {
		return nil, err
	}

	parts := make([]ContentPart, 0, len(wrapped))
	for _, w := range wrapped {
		decode, ok := partDecoders[w.Type]
		if !ok {
			// A newer Anvil sharing the database wrote a part this version
			// doesn't know. Skipping it keeps the rest of the transcript
			// readable rather than failing the whole session.
			slog.Debug("Skipping unknown message part", "type", w.Type)
			continue
		}
		part, err := decode(w.Data)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}

	return parts, nil
}

// EncodeParts encodes parts as stored in the database:
// [{"type": <tag>, "data": <part>}]. The anvil serve contract carries
// parts in the same encoding, which already has to stay readable by
// every binary sharing the database.
func EncodeParts(parts []ContentPart) (json.RawMessage, error) {
	return marshalParts(parts)
}

// DecodeParts decodes parts from [EncodeParts], skipping types this
// binary doesn't know.
func DecodeParts(data json.RawMessage) ([]ContentPart, error) {
	if len(data) == 0 {
		return nil, nil
	}
	return unmarshalParts(data)
}
