package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
)

func (s *service) EndLeadCloseCall(ctx context.Context, id, instanceID string, state SubagentCallState, lastQuestion int64, notice func(closed bool, blocking []int64) string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin close call %s: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck

	qtx := s.q.WithTx(tx)
	call, err := qtx.GetSubagentCall(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load close call %s: %w", id, err)
	}
	leadID := call.SessionID
	var blocking []int64
	if state == SubagentCallCompleted {
		blocking, err = qtx.ListCloseBlockers(ctx, db.ListCloseBlockersParams{LeadSessionID: leadID, LastQuestion: lastQuestion})
		if err != nil {
			return false, fmt.Errorf("list questions keeping lead %s open: %w", leadID, err)
		}
	}
	closed := state == SubagentCallCompleted && len(blocking) == 0
	n, err := qtx.EndBackgroundSubagentCall(ctx, db.EndBackgroundSubagentCallParams{
		State: string(state), Result: notice(closed, blocking), ID: id, InstanceID: instanceID,
	})
	if err != nil {
		return false, fmt.Errorf("end close call %s: %w", id, err)
	}
	if n != 1 {
		return false, nil
	}
	if closed {
		err := qtx.CloseLead(ctx, db.CloseLeadParams{ClosedAt: sql.NullInt64{Int64: now.UnixMilli(), Valid: true}, SessionID: leadID})
		if err != nil {
			return false, fmt.Errorf("close lead %s: %w", leadID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit close call %s: %w", id, err)
	}
	return true, nil
}
