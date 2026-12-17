package apiserver

import (
	"context"
	"encoding/json"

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
	childRef struct {
		ChildSessionID string `json:"child_session_id"`
	}
	subagentSteerParams struct {
		ChildSessionID string `json:"child_session_id"`
		Text           string `json:"text"`
		Interrupt      bool   `json:"interrupt"`
	}
	steerRef struct {
		ChildSessionID string `json:"child_session_id"`
		ID             string `json:"id"`
	}
	cancelledResult struct {
		Cancelled bool `json:"cancelled"`
	}
	textResult struct {
		Text string `json:"text"`
	}
)

// plainMethods carries Workspace methods that map one to one onto a call.
func (s *Server) plainMethods() map[string]method {
	read := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, agentAllowed: true}
	}
	human := func(fn func(context.Context, *callContext, json.RawMessage) (any, error)) method {
		return method{fn: fn, mutates: true}
	}
	return map[string]method{
		"session.rename": human(handle(s.sessionRename)),
		"session.pin":    human(handle(s.sessionPin)),
		"session.delete": human(handle(s.sessionDelete)),

		"message.list_user":      read(handle(s.messageListUser)),
		"message.branch_path":    read(handle(s.messageBranchPath)),
		"message.tree":           read(handle(s.messageTree)),
		"session.move_leaf":      human(handle(s.sessionMoveLeaf)),
		"message.write_metadata": human(handle(s.messageWriteMetadata)),

		"subagent.steer":           human(handle(s.subagentSteer)),
		"subagent.cancel":          human(handle(s.subagentCancel)),
		"subagent_call.get":        read(handle(s.subagentCallGet)),
		"subagent.steer_remove":    human(handle(s.subagentSteerRemove)),
		"subagent.steer_take_back": human(handle(s.subagentSteerTakeBack)),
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

// messageListUser lists the session's prompts, or with no session those
// of every session in working_dir.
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

// messageBranchPath flushes first, as messageList does, so every message
// event after its cursor is newer than what it returns.
func (s *Server) messageBranchPath(ctx context.Context, _ *callContext, p leafParams) (api.Messages, error) {
	if err := s.app.Messages.FlushAll(ctx); err != nil {
		return api.Messages{}, err
	}
	head := s.j.Head()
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

func (s *Server) subagentSteer(_ context.Context, _ *callContext, p subagentSteerParams) (empty, error) {
	return empty{}, s.ws.AgentSteerSubagent(p.ChildSessionID, p.Text, p.Interrupt)
}

func (s *Server) subagentCancel(_ context.Context, _ *callContext, p childRef) (cancelledResult, error) {
	return cancelledResult{Cancelled: s.ws.AgentCancelSubagent(p.ChildSessionID)}, nil
}

func (s *Server) subagentCallGet(ctx context.Context, _ *callContext, p idRef) (api.StoredSubagentCall, error) {
	call, err := s.ws.GetSubagentCall(ctx, p.ID)
	if err != nil {
		return api.StoredSubagentCall{}, err
	}
	return apiconv.StoredSubagentCall(call), nil
}

func (s *Server) subagentSteerRemove(_ context.Context, _ *callContext, p steerRef) (empty, error) {
	return empty{}, s.ws.AgentRemoveSubagentSteer(p.ChildSessionID, p.ID)
}

func (s *Server) subagentSteerTakeBack(_ context.Context, _ *callContext, p steerRef) (textResult, error) {
	text, err := s.ws.AgentTakeBackSubagentSteer(p.ChildSessionID, p.ID)
	if err != nil {
		return textResult{}, err
	}
	return textResult{Text: text}, nil
}
