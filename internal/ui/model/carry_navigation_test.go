package model

import (
	"context"
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

// carryWorkspace carries a notice under the leaf, as the coordinator does
// when the branch is owed background results, or fails.
type carryWorkspace struct {
	workspace.Workspace
	messages message.Service
	fail     bool
	carried  string
}

func (w *carryWorkspace) AgentCarryResults(ctx context.Context, sessionID string) (string, error) {
	sess, err := w.GetSession(ctx, sessionID)
	if err != nil {
		return "", err
	}
	if w.fail {
		return sess.LeafMessageID, errors.New("carry failed")
	}
	notice, err := w.messages.Create(ctx, sessionID, message.CreateMessageParams{
		ParentMessageID: sess.LeafMessageID, Role: message.User, MessageType: message.MessageTypeJobEvent,
		Parts: []message.ContentPart{message.TextContent{Text: "carried"}},
	})
	if err != nil {
		return "", err
	}
	w.carried = notice.ID
	return notice.ID, nil
}

func TestNavigationLandsOnTheCarriedNotice(t *testing.T) {
	m, f, _ := branchUI(t)
	source := seedUserSource(t, f, m.session.ID, "edit me")
	ws := &carryWorkspace{Workspace: f.Workspace, messages: f.Messages}
	m.com.Workspace = ws

	done := completeNavigation(t, m, editSource(m, source))

	require.Equal(t, ws.carried, done.leafID, "the summary offer targets the carried notice")
	require.Equal(t, ws.carried, m.session.LeafMessageID)
	require.Equal(t, ws.carried, done.messages[len(done.messages)-1].ID)
}

func TestAFailedCarryStillNavigatesAndWarns(t *testing.T) {
	m, f, _ := branchUI(t)
	source := seedUserSource(t, f, m.session.ID, "edit me")
	m.com.Workspace = &carryWorkspace{Workspace: f.Workspace, messages: f.Messages, fail: true}

	cmd := editSource(m, source)
	done, ok := findMsg[navigateTreeDoneMsg](collectMsgs(cmd))
	require.True(t, ok)
	require.Equal(t, source.ParentMessageID, done.leafID)
	_, after := m.Update(done)

	var warned bool
	for _, msg := range collectMsgs(after) {
		if info, ok := msg.(util.InfoMsg); ok && info.Type == util.InfoTypeWarn {
			warned = true
		}
	}
	require.True(t, warned)
	require.Equal(t, source.ParentMessageID, m.session.LeafMessageID)
}

// editSource navigates to the user message source, as editing it would.
func editSource(m *UI, source message.Message) tea.Cmd {
	return m.navigateToTreeNode(dialog.ActionNavigateTree{MessageID: source.ID, ParentMessageID: source.ParentMessageID, Role: message.User, Source: source})
}

func TestNavigatingToANoticeLandsOnItWithoutEditingIt(t *testing.T) {
	m, f, source := branchUI(t)
	notice, err := f.Messages.Create(f.Context, m.session.ID, message.CreateMessageParams{
		ParentMessageID: source.ID, Role: message.User, MessageType: message.MessageTypeJobEvent,
		Parts: []message.ContentPart{message.TextContent{Text: "<system_reminder>notice</system_reminder>"}},
	})
	require.NoError(t, err)
	m.textarea.SetValue("")

	done := completeNavigation(t, m, m.navigateToTreeNode(dialog.ActionNavigateTree{
		MessageID: notice.ID, ParentMessageID: notice.ParentMessageID, Role: message.User, Source: notice,
	}))

	require.Equal(t, notice.ID, done.leafID)
	require.Empty(t, m.textarea.Value(), "a notice isn't the user's to edit")
}
