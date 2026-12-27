package session

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
)

// SubagentOrigin says what spawned a subagent.
type SubagentOrigin string

// SubagentOriginTask is a subagent spawned by the task tool.
const SubagentOriginTask SubagentOrigin = "task"

// Subagent is the stored identity of a subagent's child session: what it
// is called and what it ran as, so it can be resumed the same way.
type Subagent struct {
	SessionID       string
	ParentSessionID string
	// Handle names the subagent to its parent. It is unique among the
	// parent's subagents.
	Handle    string
	Origin    SubagentOrigin
	AgentType string
	Depth     int
	Provider  string
	Model     string
}

// SubagentCallKind says whether a task call started a subagent or resumed
// one.
type SubagentCallKind string

const (
	SubagentCallNew    SubagentCallKind = "new"
	SubagentCallResume SubagentCallKind = "resume"
)

// SubagentCallState says where a background task call is. Foreground
// calls have none.
type SubagentCallState string

const (
	SubagentCallRunning     SubagentCallState = "running"
	SubagentCallCompleted   SubagentCallState = "completed"
	SubagentCallFailed      SubagentCallState = "failed"
	SubagentCallCancelled   SubagentCallState = "cancelled"
	SubagentCallInterrupted SubagentCallState = "interrupted"
)

// SubagentCall links one task call to the child session it ran in.
type SubagentCall struct {
	// ID is the call's agent tool session ID (messageID$$toolCallID).
	ID        string
	SessionID string
	Kind      SubagentCallKind
	// Cost is what the child spent during this call. CreatedAt and
	// FinishedAt are Unix seconds; FinishedAt is 0 while it runs.
	Cost       float64
	CreatedAt  int64
	FinishedAt int64

	// Background marks a call that ran in the background. The fields
	// below are empty for foreground calls.
	Background bool
	State      SubagentCallState
	// InstanceID and Pid name the Anvil process running the call, and
	// InstanceStartToken (jobstore.StartToken, 0 when unknown) tells it
	// from a later process with the same pid.
	InstanceID         string
	Pid                int
	InstanceStartToken int64
	// Result is the notice for the parent, set when the call ends.
	Result string
	// NotifiedAt is when the notice reached the parent, in Unix seconds;
	// 0 until then.
	NotifiedAt int64
}

// BackgroundCall is a background task call whose notice hasn't reached
// its parent yet. It leaves out the notice itself, which can be long and
// is read only for the calls that need it (GetSubagentCall).
type BackgroundCall struct {
	ID, SessionID, ParentSessionID, Handle string
	// AgentType and Description (the child session's title) say what the
	// subagent was doing.
	AgentType, Description string
	State                  SubagentCallState
	InstanceID             string
	Pid                    int
	InstanceStartToken     int64
}

// minHandleSuffix is the shortest hex suffix a handle gets; a suffix that
// collides with a sibling's is lengthened one digit at a time.
const minHandleSuffix = 4

// CreateSubagent stores s with a handle unique among its parent's
// subagents. A Handle on s is the preferred handle, taken as is when free;
// otherwise the handle is <Handle or type>-<hex suffix>, derived from the
// child session ID.
func (s *service) CreateSubagent(ctx context.Context, sub Subagent) (Subagent, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Subagent{}, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	sub, err = s.createSubagent(ctx, tx, sub)
	if err != nil {
		return Subagent{}, err
	}
	if err := tx.Commit(); err != nil {
		return Subagent{}, fmt.Errorf("commit subagent %s: %w", sub.SessionID, err)
	}
	return sub, nil
}

// createSubagent is CreateSubagent in tx.
func (s *service) createSubagent(ctx context.Context, tx *sql.Tx, sub Subagent) (Subagent, error) {
	qtx := s.q.WithTx(tx)

	free := func(candidate string) (bool, error) {
		taken, err := qtx.SubagentHandleExists(ctx, db.SubagentHandleExistsParams{ParentSessionID: sub.ParentSessionID, Handle: candidate})
		if err != nil {
			return false, fmt.Errorf("check subagent handle %s: %w", candidate, err)
		}
		return taken == 0, nil
	}
	base := sub.AgentType
	if sub.Handle != "" {
		base = sub.Handle
		ok, err := free(sub.Handle)
		if err != nil {
			return Subagent{}, err
		}
		if !ok {
			sub.Handle = ""
		}
	}
	// Take the shortest free suffix, adding one hash digit per collision.
	hash := HashID(sub.SessionID)
	suffix, rest := hash[:minHandleSuffix], hash[minHandleSuffix:]
	for sub.Handle == "" {
		candidate := base + "-" + suffix
		ok, err := free(candidate)
		if err != nil {
			return Subagent{}, err
		}
		if ok {
			sub.Handle = candidate
			break
		}
		if rest == "" {
			return Subagent{}, fmt.Errorf("no free handle for subagent %s", sub.SessionID)
		}
		suffix, rest = suffix+rest[:1], rest[1:]
	}
	if err := qtx.CreateSubagent(ctx, db.CreateSubagentParams{
		SessionID:       sub.SessionID,
		ParentSessionID: sub.ParentSessionID,
		Handle:          sub.Handle,
		Origin:          string(sub.Origin),
		AgentType:       sub.AgentType,
		Depth:           int64(sub.Depth),
		Provider:        sub.Provider,
		Model:           sub.Model,
	}); err != nil {
		return Subagent{}, fmt.Errorf("create subagent %s: %w", sub.SessionID, err)
	}
	return sub, nil
}

// GetSubagentByHandle returns the direct child of parentID called handle.
func (s *service) GetSubagentByHandle(ctx context.Context, parentID, handle string) (Subagent, error) {
	row, err := s.q.GetSubagentByHandle(ctx, db.GetSubagentByHandleParams{ParentSessionID: parentID, Handle: handle})
	if err != nil {
		return Subagent{}, err
	}
	return subagentFromDB(row), nil
}

func (s *service) GetSubagent(ctx context.Context, sessionID string) (Subagent, error) {
	row, err := s.q.GetSubagent(ctx, sessionID)
	if err != nil {
		return Subagent{}, err
	}
	return subagentFromDB(row), nil
}

func subagentFromDB(row db.Subagent) Subagent {
	return Subagent{
		SessionID:       row.SessionID,
		ParentSessionID: row.ParentSessionID,
		Handle:          row.Handle,
		Origin:          SubagentOrigin(row.Origin),
		AgentType:       row.AgentType,
		Depth:           int(row.Depth),
		Provider:        row.Provider,
		Model:           row.Model,
	}
}

// CreateSubagentCall stores the link between a task call and its child
// session.
func (s *service) CreateSubagentCall(ctx context.Context, call SubagentCall) error {
	return createSubagentCall(ctx, s.q, call)
}

func createSubagentCall(ctx context.Context, q *db.Queries, call SubagentCall) error {
	var background int64
	if call.Background {
		background = 1
	}
	return q.CreateSubagentCall(ctx, db.CreateSubagentCallParams{
		ID: call.ID, SessionID: call.SessionID, Kind: string(call.Kind),
		Background: background, State: string(call.State), InstanceID: call.InstanceID, Pid: int64(call.Pid),
		InstanceStartToken: call.InstanceStartToken,
	})
}

// GetSubagentCall returns the link stored for the task call id.
func (s *service) GetSubagentCall(ctx context.Context, id string) (SubagentCall, error) {
	row, err := s.q.GetSubagentCall(ctx, id)
	if err != nil {
		return SubagentCall{}, err
	}
	return subagentCallFromRow(row), nil
}

// ListSubagentCalls implements Service.
func (s *service) ListSubagentCalls(ctx context.Context, sessionID string) ([]SubagentCall, error) {
	rows, err := s.q.ListSubagentCalls(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list the calls of %s: %w", sessionID, err)
	}
	var calls []SubagentCall
	for _, row := range rows {
		calls = append(calls, subagentCallFromRow(row))
	}
	return calls, nil
}

// ListSubagentCallsByID implements Service.
func (s *service) ListSubagentCallsByID(ctx context.Context, ids []string) ([]SubagentCall, error) {
	rows, err := s.q.ListSubagentCallsByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list %d calls by ID: %w", len(ids), err)
	}
	var calls []SubagentCall
	for _, row := range rows {
		calls = append(calls, subagentCallFromRow(row))
	}
	return calls, nil
}

func subagentCallFromRow(row db.SubagentCall) SubagentCall {
	return SubagentCall{
		ID: row.ID, SessionID: row.SessionID, Kind: SubagentCallKind(row.Kind),
		Cost: row.Cost, CreatedAt: row.CreatedAt, FinishedAt: row.FinishedAt.Int64,
		Background: row.Background == 1, State: SubagentCallState(row.State),
		InstanceID: row.InstanceID, Pid: int(row.Pid), InstanceStartToken: row.InstanceStartToken,
		Result: row.Result, NotifiedAt: row.NotifiedAt.Int64,
	}
}

// ListSubagentCallResults implements Service.
func (s *service) ListSubagentCallResults(ctx context.Context, sessionID string) ([]string, error) {
	results, err := s.q.ListSubagentCallResults(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list the call results of %s: %w", sessionID, err)
	}
	return results, nil
}

// EndBackgroundSubagentCall implements Service.
func (s *service) EndBackgroundSubagentCall(ctx context.Context, id, instanceID string, state SubagentCallState, result string) (bool, error) {
	n, err := s.q.EndBackgroundSubagentCall(ctx, db.EndBackgroundSubagentCallParams{
		State: string(state), Result: result, ID: id, InstanceID: instanceID,
	})
	if err != nil {
		return false, fmt.Errorf("end background call %s: %w", id, err)
	}
	return n == 1, nil
}

// TakeOverBackgroundSubagentCall implements Service.
func (s *service) TakeOverBackgroundSubagentCall(ctx context.Context, id, from string, to SubagentCall) (bool, error) {
	n, err := s.q.TakeOverBackgroundSubagentCall(ctx, db.TakeOverBackgroundSubagentCallParams{
		InstanceID: to.InstanceID, Pid: int64(to.Pid), InstanceStartToken: to.InstanceStartToken,
		ID: id, FromInstanceID: from,
	})
	if err != nil {
		return false, fmt.Errorf("take over background call %s: %w", id, err)
	}
	return n == 1, nil
}

// ClaimSubagentNotices implements Service.
func (s *service) ClaimSubagentNotices(ctx context.Context, tx *sql.Tx, ids []string, at time.Time) ([]string, error) {
	qtx := s.q.WithTx(tx)
	var won []string
	for _, id := range ids {
		n, err := qtx.ClaimSubagentNotice(ctx, db.ClaimSubagentNoticeParams{
			NotifiedAt: sql.NullInt64{Int64: at.Unix(), Valid: true}, ID: id,
		})
		if err != nil {
			return nil, fmt.Errorf("claim notice of %s: %w", id, err)
		}
		if n == 1 {
			won = append(won, id)
		}
	}
	return won, nil
}

// ListPendingBackgroundCalls implements Service.
func (s *service) ListPendingBackgroundCalls(ctx context.Context) ([]BackgroundCall, error) {
	rows, err := s.q.ListPendingBackgroundCalls(ctx)
	if err != nil {
		return nil, fmt.Errorf("list undelivered background calls: %w", err)
	}
	calls := make([]BackgroundCall, 0, len(rows))
	for _, row := range rows {
		calls = append(calls, BackgroundCall{
			ID: row.ID, SessionID: row.SessionID, ParentSessionID: row.ParentSessionID, Handle: row.Handle,
			AgentType: row.AgentType, Description: row.Title,
			State: SubagentCallState(row.State), InstanceID: row.InstanceID, Pid: int(row.Pid),
			InstanceStartToken: row.InstanceStartToken,
		})
	}
	return calls, nil
}

// FinishSubagentCall records that the task call id has returned.
func (s *service) FinishSubagentCall(ctx context.Context, id string) error {
	return s.q.FinishSubagentCall(ctx, id)
}

// RollUpChildCost adds to its parent, and to the task call callID when it
// isn't "", the cost childID incurred since the last rollup. It's atomic,
// so concurrent rollups of siblings, and repeated rollups of one child,
// never lose or double count cost.
func (s *service) RollUpChildCost(ctx context.Context, childID, callID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	qtx := s.q.WithTx(tx)
	child, err := qtx.GetSessionByID(ctx, childID)
	if err != nil {
		return fmt.Errorf("get child session %s: %w", childID, err)
	}
	delta := child.Cost - child.CostRolledUp
	if err := validCostDelta(delta); err != nil {
		return fmt.Errorf("roll up cost of %s: %w", childID, err)
	}
	if delta == 0 {
		// Nothing new: writing anything would only bump updated_at.
		return nil
	}
	rolled, err := qtx.AddSessionCost(ctx, db.AddSessionCostParams{Delta: delta, ID: child.ParentSessionID.String})
	if err != nil {
		return fmt.Errorf("add cost of %s to parent: %w", childID, err)
	}
	if rolled == 0 {
		return fmt.Errorf("add cost of %s to parent: parent session not found", childID)
	}
	if callID != "" {
		if err := qtx.AddSubagentCallCost(ctx, db.AddSubagentCallCostParams{Delta: delta, ID: callID}); err != nil {
			return fmt.Errorf("add cost of %s to call %s: %w", childID, callID, err)
		}
	}
	if err := qtx.MarkChildCostRolledUp(ctx, childID); err != nil {
		return fmt.Errorf("mark cost of %s rolled up: %w", childID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit cost rollup of %s: %w", childID, err)
	}
	if child.ParentSessionID.Valid {
		if parent, err := s.Get(ctx, child.ParentSessionID.String); err == nil {
			s.Publish(pubsub.UpdatedEvent, parent)
		}
	}
	return nil
}
