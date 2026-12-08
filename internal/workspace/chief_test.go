package workspace_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func modelChange() message.CreateMessageParams {
	return message.CreateMessageParams{
		Role: message.System, MessageType: message.MessageTypeModelChange,
		Parts: []message.ContentPart{message.ModelChangeContent{ModelID: "m"}},
	}
}

// chiefFixture returns a workspace without a coordinator, a marked chief
// session and an ordinary one.
func chiefFixture(t *testing.T) (*branchfixture.Fixture, *workspace.AppWorkspace, session.Session, session.Session) {
	t.Helper()
	f := branchfixture.New(t)
	ws := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, Messages: f.Messages}, f.Config)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	other, err := f.Workspace.CreateSession(f.Context, "other")
	require.NoError(t, err)
	return f, ws, chief, other
}

func TestChiefSessionIsReadOnlyOutsideTheChiefWindow(t *testing.T) {
	f, ws, chief, other := chiefFixture(t)
	ctx := f.Context
	require.Empty(t, ws.ChiefSessionID(), "this process isn't the chief")

	require.ErrorIs(t, ws.WriteMetadataEntry(ctx, chief.ID, modelChange()), session.ErrChiefReadOnly)
	written, err := f.Messages.List(ctx, chief.ID)
	require.NoError(t, err)
	require.Empty(t, written, "nothing was written")

	require.ErrorIs(t, ws.MoveLeaf(ctx, chief.ID, ""), session.ErrChiefReadOnly)
	require.ErrorIs(t, ws.AgentRegenerateTitle(ctx, chief.ID), session.ErrChiefReadOnly)
	_, err = ws.AgentStartBranchSummary(agent.BranchSummaryRequest{SessionID: chief.ID})
	require.ErrorIs(t, err, session.ErrChiefReadOnly)
	require.ErrorIs(t, ws.AgentDiscardBranchSummary(ctx, chief.ID, "summary"), session.ErrChiefReadOnly)
	_, err = ws.SaveSession(ctx, chief)
	require.ErrorIs(t, err, session.ErrChiefReadOnly)
	require.ErrorIs(t, ws.RenameSession(ctx, chief.ID, "renamed", true), session.ErrChiefReadOnly)
	require.ErrorIs(t, ws.SetSessionPin(ctx, chief.ID, true, "note"), session.ErrChiefReadOnly)
	got, err := f.Sessions.Get(ctx, chief.ID)
	require.NoError(t, err)
	require.Equal(t, "Chief of staff", got.Title, "the rename didn't land")

	require.NoError(t, ws.WriteMetadataEntry(ctx, other.ID, modelChange()), "other sessions are untouched")
}

func TestTheChiefWindowWritesToTheChiefSession(t *testing.T) {
	f, ws, chief, _ := chiefFixture(t)
	ctx := f.Context
	f.Config.Overrides().ChiefSessionID = chief.ID

	require.Equal(t, chief.ID, ws.ChiefSessionID())
	require.NoError(t, ws.WriteMetadataEntry(ctx, chief.ID, modelChange()))
	written, err := f.Messages.List(ctx, chief.ID)
	require.NoError(t, err)
	require.Len(t, written, 1)
}

func TestTheChiefWindowCreatesNoOtherSession(t *testing.T) {
	f, ws, chief, _ := chiefFixture(t)
	before, err := f.Sessions.List(f.Context, "")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID

	_, err = ws.CreateSession(f.Context, "New Session")

	require.ErrorIs(t, err, workspace.ErrChiefWindowSessions)
	after, err := f.Sessions.List(f.Context, "")
	require.NoError(t, err)
	require.Len(t, after, len(before), "no session was created")
}
