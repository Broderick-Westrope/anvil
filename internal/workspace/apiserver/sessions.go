package apiserver

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

type (
	idRef struct {
		ID string `json:"id"`
	}
	sessionRenameParams struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Custom bool   `json:"custom"`
	}
	sessionPinParams struct {
		ID     string `json:"id"`
		Pinned bool   `json:"pinned"`
		Note   string `json:"note"`
	}
	listUserParams struct {
		SessionID  string `json:"session_id"`
		WorkingDir string `json:"working_dir"`
	}
	leafParams struct {
		SessionID string `json:"session_id"`
		LeafID    string `json:"leaf_id"`
	}
	branchPathParams struct {
		SessionID string `json:"session_id"`
		LeafID    string `json:"leaf_id"`
		CallID    string `json:"call_id"`
		Before    string `json:"before"`
		Limit     int    `json:"limit"`
	}
	leafResult struct {
		LeafID string `json:"leaf_id"`
	}
)

func (s *Server) sessionMethods() map[string]method {
	return map[string]method{
		"session.rename":           {fn: handle(s.sessionRename), mutates: true},
		"session.pin":              {fn: handle(s.sessionPin), mutates: true},
		"session.delete":           {fn: handle(s.sessionDelete), mutates: true},
		"session.move_leaf":        {fn: handle(s.sessionMoveLeaf), mutates: true},
		"session.regenerate_title": {fn: handle(s.sessionRegenerateTitle), mutates: true},
		"session.compact":          {fn: handle(s.sessionCompact), mutates: true},
		"session.carry_results":    {fn: handle(s.sessionCarryResults), mutates: true},
		"message.list_user":        {fn: handle(s.messageListUser), agentAllowed: true},
		"message.branch_path":      {fn: handle(s.messageBranchPath), agentAllowed: true},
		"message.get":              {fn: handle(s.messageGet), agentAllowed: true},
		"message.tree":             {fn: handle(s.messageTree), agentAllowed: true},
		"message.write_metadata":   {fn: handle(s.messageWriteMetadata), mutates: true},
	}
}

func (s *Server) sessionRename(ctx context.Context, _ *callContext, p sessionRenameParams) (api.Session, error) {
	if err := s.ws.RenameSession(ctx, p.ID, p.Title, p.Custom); err != nil {
		return api.Session{}, err
	}
	sess, err := s.ws.GetSession(ctx, p.ID)
	if err != nil {
		return api.Session{}, err
	}
	return apiconv.Session(sess), nil
}

func (s *Server) sessionPin(ctx context.Context, _ *callContext, p sessionPinParams) (empty, error) {
	return empty{}, s.ws.SetSessionPin(ctx, p.ID, p.Pinned, p.Note)
}

func (s *Server) sessionDelete(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.DeleteSession(ctx, p.ID)
}

func (s *Server) messageListUser(ctx context.Context, _ *callContext, p listUserParams) ([]api.Message, error) {
	var msgs []message.Message
	var err error
	if p.SessionID != "" {
		msgs, err = s.ws.ListUserMessages(ctx, p.SessionID)
	} else {
		msgs, err = s.ws.ListUserMessagesByWorkingDir(ctx, p.WorkingDir)
	}
	if err != nil {
		return nil, err
	}
	return apiconv.Messages(msgs)
}

func (s *Server) messageBranchPath(ctx context.Context, _ *callContext, p branchPathParams) (api.Messages, error) {
	if err := s.app.Messages.FlushAll(ctx); err != nil {
		return api.Messages{}, err
	}
	head := s.j.Head()
	if p.Limit > 0 {
		window, err := s.branchWindow(ctx, p)
		window.Seq = s.j.Cursor(head)
		return window, err
	}
	if p.CallID != "" {
		return api.Messages{}, &api.Error{Reason: api.ReasonBadRequest, Message: "call_id needs a limit"}
	}
	if p.Before != "" {
		return api.Messages{}, &api.Error{Reason: api.ReasonBadRequest, Message: "before needs a limit"}
	}
	msgs, err := s.ws.GetBranchPath(ctx, p.LeafID)
	if err != nil {
		return api.Messages{}, err
	}
	wire, err := apiconv.Messages(msgs)
	if err != nil {
		return api.Messages{}, err
	}
	return api.Messages{Messages: wire, Seq: s.j.Cursor(head)}, nil
}

func (s *Server) messageGet(ctx context.Context, _ *callContext, p idRef) (api.Message, error) {
	err := s.app.Messages.Flush(ctx, p.ID)
	if err != nil {
		return api.Message{}, err
	}
	msg, err := s.app.Messages.Get(ctx, p.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return api.Message{}, &api.Error{Reason: api.ReasonNotFound, Message: "no message " + p.ID}
	}
	if err != nil {
		return api.Message{}, err
	}
	return apiconv.Message(msg)
}

func (s *Server) messageTree(ctx context.Context, _ *callContext, p sessionRef) ([]api.Message, error) {
	msgs, err := s.ws.GetAllSessionMessages(ctx, p.SessionID)
	if err != nil {
		return nil, err
	}
	return apiconv.Messages(msgs)
}

func (s *Server) sessionMoveLeaf(ctx context.Context, _ *callContext, p leafParams) (empty, error) {
	return empty{}, s.ws.MoveLeaf(ctx, p.SessionID, p.LeafID)
}

func (s *Server) messageWriteMetadata(ctx context.Context, _ *callContext, p api.MetadataEntry) (empty, error) {
	params, err := apiconv.FromMetadataEntry(p)
	if err != nil {
		return empty{}, &api.Error{Reason: api.ReasonBadRequest, Message: err.Error()}
	}
	return empty{}, s.ws.WriteMetadataEntry(ctx, p.SessionID, params)
}

func (s *Server) sessionRegenerateTitle(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.AgentRegenerateTitle(ctx, p.ID)
}

func (s *Server) sessionCompact(ctx context.Context, _ *callContext, p idRef) (empty, error) {
	return empty{}, s.ws.AgentSummarize(ctx, p.ID)
}

func (s *Server) sessionCarryResults(ctx context.Context, _ *callContext, p idRef) (leafResult, error) {
	leaf, err := s.ws.AgentCarryResults(ctx, p.ID)
	if err != nil {
		return leafResult{}, err
	}
	return leafResult{LeafID: leaf}, nil
}
