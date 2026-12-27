package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// mockSessionService is a minimal mock of session.Service for testing resolveSession.
type mockSessionService struct {
	// Leads is never called by resolveSession.
	session.Leads
	sessions []session.Session
	created  []session.Session
}

func (m *mockSessionService) Subscribe(context.Context) <-chan pubsub.Event[session.Session] {
	return make(chan pubsub.Event[session.Session])
}

func (m *mockSessionService) Create(_ context.Context, title, _ string) (session.Session, error) {
	s := session.Session{ID: "new-session-id", Title: title}
	m.created = append(m.created, s)
	return s, nil
}

func (m *mockSessionService) CreateTitleSession(context.Context, string) (session.Session, error) {
	return session.Session{}, nil
}

func (m *mockSessionService) CreateTaskSession(context.Context, string, string, string) (session.Session, error) {
	return session.Session{}, nil
}

func (m *mockSessionService) Get(_ context.Context, id string) (session.Session, error) {
	for _, s := range m.sessions {
		if s.ID == id {
			return s, nil
		}
	}
	return session.Session{}, sql.ErrNoRows
}

func (m *mockSessionService) GetLast(_ context.Context, _ string) (session.Session, error) {
	if len(m.sessions) > 0 {
		return m.sessions[0], nil
	}
	return session.Session{}, sql.ErrNoRows
}

func (m *mockSessionService) GetLastGlobal(_ context.Context) (session.Session, error) {
	if len(m.sessions) > 0 {
		return m.sessions[0], nil
	}
	return session.Session{}, sql.ErrNoRows
}

func (m *mockSessionService) List(_ context.Context, _ string) ([]session.Session, error) {
	return m.sessions, nil
}

func (m *mockSessionService) Save(_ context.Context, s session.Session) (session.Session, error) {
	return s, nil
}

func (m *mockSessionService) SetWorkingDir(_ context.Context, id, workingDir string) (session.Session, error) {
	return session.Session{ID: id, WorkingDir: workingDir}, nil
}

func (m *mockSessionService) UpdateTitleAndUsage(context.Context, string, string, bool, int64, int64, float64) error {
	return nil
}

func (m *mockSessionService) Rename(context.Context, string, string, bool) error {
	return nil
}

func (m *mockSessionService) SetPin(context.Context, string, bool, string) error {
	return nil
}

func (m *mockSessionService) ListPinned(context.Context) ([]session.Session, error) {
	return nil, nil
}

func (m *mockSessionService) Delete(context.Context, string) error {
	return nil
}

func (m *mockSessionService) CreateAgentToolSessionID(messageID, toolCallID string) string {
	return fmt.Sprintf("%s$$%s", messageID, toolCallID)
}

func (m *mockSessionService) ParseAgentToolSessionID(sessionID string) (string, string, bool) {
	parts := strings.Split(sessionID, "$$")
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func (m *mockSessionService) MoveLeaf(context.Context, string, string) error {
	return nil
}

func (m *mockSessionService) Refresh(context.Context, string) error {
	return nil
}

func (m *mockSessionService) IsAgentToolSession(sessionID string) bool {
	_, _, ok := m.ParseAgentToolSessionID(sessionID)
	return ok
}

func newTestApp(t *testing.T, sessions session.Service) *App {
	t.Helper()
	store, err := config.Init(t.TempDir(), "", false)
	require.NoError(t, err)
	return &App{Sessions: sessions, config: store}
}

func TestResolveSession_NewSession(t *testing.T) {
	mock := &mockSessionService{}
	app := newTestApp(t, mock)

	sess, err := app.resolveSession(t.Context(), "", false)
	require.NoError(t, err)
	require.Equal(t, "new-session-id", sess.ID)
	require.Len(t, mock.created, 1)
}

func TestResolveSession_ContinueByID(t *testing.T) {
	mock := &mockSessionService{
		sessions: []session.Session{
			{ID: "existing-id", Title: "Old session"},
		},
	}
	app := newTestApp(t, mock)

	sess, err := app.resolveSession(t.Context(), "existing-id", false)
	require.NoError(t, err)
	require.Equal(t, "existing-id", sess.ID)
	require.Equal(t, "Old session", sess.Title)
	require.Empty(t, mock.created)
}

func TestResolveSession_ContinueByID_NotFound(t *testing.T) {
	mock := &mockSessionService{}
	app := newTestApp(t, mock)

	_, err := app.resolveSession(t.Context(), "nonexistent", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "session not found")
}

func TestResolveSession_ContinueByID_ChildSession(t *testing.T) {
	mock := &mockSessionService{
		sessions: []session.Session{
			{ID: "child-id", ParentSessionID: "parent-id", Title: "Child session"},
		},
	}
	app := newTestApp(t, mock)

	_, err := app.resolveSession(t.Context(), "child-id", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot continue a child session")
}

func TestResolveSession_ContinueByID_AgentToolSession(t *testing.T) {
	mock := &mockSessionService{}
	app := newTestApp(t, mock)

	_, err := app.resolveSession(t.Context(), "msg123$$tool456", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot continue an agent tool session")
}

func TestResolveSession_Last(t *testing.T) {
	mock := &mockSessionService{
		sessions: []session.Session{
			{ID: "most-recent", Title: "Latest session"},
			{ID: "older", Title: "Older session"},
		},
	}
	app := newTestApp(t, mock)

	sess, err := app.resolveSession(t.Context(), "", true)
	require.NoError(t, err)
	require.Equal(t, "most-recent", sess.ID)
	require.Empty(t, mock.created)
}

func TestResolveSession_Last_NoSessions(t *testing.T) {
	mock := &mockSessionService{}
	app := newTestApp(t, mock)

	_, err := app.resolveSession(t.Context(), "", true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no sessions found")
}

func (m *mockSessionService) CreateSubagent(context.Context, session.Subagent) (session.Subagent, error) {
	return session.Subagent{}, nil
}

func (m *mockSessionService) GetSubagent(context.Context, string) (session.Subagent, error) {
	return session.Subagent{}, sql.ErrNoRows
}

func (m *mockSessionService) GetSubagentByHandle(context.Context, string, string) (session.Subagent, error) {
	return session.Subagent{}, sql.ErrNoRows
}

func (m *mockSessionService) CreateSubagentCall(context.Context, session.SubagentCall) error {
	return nil
}

func (m *mockSessionService) GetSubagentCall(context.Context, string) (session.SubagentCall, error) {
	return session.SubagentCall{}, sql.ErrNoRows
}

func (m *mockSessionService) ListSubagentCalls(context.Context, string) ([]session.SubagentCall, error) {
	return nil, nil
}

func (m *mockSessionService) ListSubagentCallsByID(context.Context, []string) ([]session.SubagentCall, error) {
	return nil, nil
}

func (m *mockSessionService) ListSubagentCallResults(context.Context, string) ([]string, error) {
	return nil, nil
}

func (m *mockSessionService) RollUpChildCost(context.Context, string, string) error { return nil }

func (m *mockSessionService) FinishSubagentCall(context.Context, string) error { return nil }

func (m *mockSessionService) EndBackgroundSubagentCall(context.Context, string, string, session.SubagentCallState, string) (bool, error) {
	return false, nil
}

func (m *mockSessionService) TakeOverBackgroundSubagentCall(context.Context, string, string, session.SubagentCall) (bool, error) {
	return false, nil
}

func (m *mockSessionService) ClaimSubagentNotices(context.Context, *sql.Tx, []string, time.Time) ([]string, error) {
	return nil, nil
}

func (m *mockSessionService) ListPendingBackgroundCalls(context.Context) ([]session.BackgroundCall, error) {
	return nil, nil
}

func (m *mockSessionService) SetSubagentCallStart(context.Context, string, string, string) error {
	return nil
}

func (m *mockSessionService) SetBackgroundJobStart(context.Context, string, string, string) error {
	return nil
}

func (m *mockSessionService) PendingStarts(context.Context, string) (map[string]string, error) {
	return nil, nil
}

func (m *mockSessionService) AddCost(context.Context, string, float64) error { return nil }

func (m *mockSessionService) UsageSummary(context.Context, int64, int64, string) (session.UsageSummary, error) {
	return session.UsageSummary{}, nil
}
