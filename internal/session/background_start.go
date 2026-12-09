package session

import (
	"context"
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
)

// SetSubagentCallStart implements Service.
func (s *service) SetSubagentCallStart(ctx context.Context, callID, messageID string) error {
	err := s.q.SetSubagentCallStart(ctx, db.SetSubagentCallStartParams{StartMessageID: messageID, ID: callID})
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
	err := s.q.SetBackgroundJobStart(ctx, db.SetBackgroundJobStartParams{StartMessageID: messageID, ID: key, SessionID: sessionID})
	if err != nil {
		return fmt.Errorf("set start of background job %s: %w", jobID, err)
	}
	return nil
}

// PendingStarts implements Service.
func (s *service) PendingStarts(ctx context.Context, sessionID string) (map[string]string, error) {
	calls, err := s.q.ListPendingSubagentCallStarts(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list background call starts of %s: %w", sessionID, err)
	}
	jobs, err := s.q.ListBackgroundJobStarts(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list background job starts of %s: %w", sessionID, err)
	}
	starts := make(map[string]string, len(calls)+len(jobs))
	for _, call := range calls {
		starts[call.ID] = call.StartMessageID
	}
	for _, job := range jobs {
		starts[jobstore.FormatID(job.ID)] = job.StartMessageID
	}
	return starts, nil
}
