package session

import (
	"context"
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
)

// SetSubagentCallStart implements Service.
func (s *service) SetSubagentCallStart(ctx context.Context, sessionID, callID, messageID string) error {
	err := s.q.SetSubagentCallStart(ctx, db.SetSubagentCallStartParams{SessionID: sessionID, CallID: callID, MessageID: messageID})
	if err != nil {
		return fmt.Errorf("set start of background call %s: %w", callID, err)
	}
	return nil
}

// SetBackgroundJobStart implements Service.
func (s *service) SetBackgroundJobStart(ctx context.Context, sessionID, jobID, messageID string) error {
	key, ok := jobstore.ParseID(jobID)
	if !ok {
		return nil
	}
	err := s.q.SetBackgroundJobStart(ctx, db.SetBackgroundJobStartParams{SessionID: sessionID, JobID: jobID, MessageID: messageID, JobKey: key})
	if err != nil {
		return fmt.Errorf("set start of background job %s: %w", jobID, err)
	}
	return nil
}

// PendingStarts implements Service.
func (s *service) PendingStarts(ctx context.Context, sessionID string) (map[string]string, error) {
	rows, err := s.q.ListPendingStarts(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list background starts of %s: %w", sessionID, err)
	}
	starts := make(map[string]string, len(rows))
	for _, row := range rows {
		starts[row.SourceID] = row.MessageID
	}
	return starts, nil
}
