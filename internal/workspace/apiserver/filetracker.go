package apiserver

import (
	"context"

	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type (
	fileParams struct {
		SessionID string `json:"session_id"`
		Path      string `json:"path"`
	}
	readAtResult struct {
		// ReadAt is Unix ms, or 0 when the session never read the file.
		ReadAt int64 `json:"read_at"`
	}
)

func (s *Server) filetrackerMethods() map[string]method {
	return map[string]method{
		"filetracker.record_read": {fn: handle(s.filetrackerRecordRead), mutates: true},
		"filetracker.last_read":   {fn: handle(s.filetrackerLastRead), agentAllowed: true},
		"filetracker.list":        {fn: handle(s.filetrackerList), agentAllowed: true},
	}
}

func (s *Server) filetrackerRecordRead(ctx context.Context, _ *callContext, p fileParams) (empty, error) {
	s.ws.FileTrackerRecordRead(ctx, p.SessionID, p.Path)
	return empty{}, nil
}

func (s *Server) filetrackerLastRead(ctx context.Context, _ *callContext, p fileParams) (readAtResult, error) {
	return readAtResult{ReadAt: apiconv.UnixMillis(s.ws.FileTrackerLastReadTime(ctx, p.SessionID, p.Path))}, nil
}

func (s *Server) filetrackerList(ctx context.Context, _ *callContext, p sessionRef) ([]string, error) {
	paths, err := s.ws.FileTrackerListReadFiles(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	if paths == nil {
		paths = []string{}
	}
	return paths, nil
}
