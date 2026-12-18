package remote_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
)

func wireMessage(t *testing.T, id, sessionID, text string) api.Message {
	t.Helper()
	m, err := apiconv.Message(message.Message{
		ID: id, SessionID: sessionID, Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: text}},
	})
	require.NoError(t, err)
	return m
}

func TestSaveSessionSavesTheTitleAsCustom(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("session.rename", api.Session{ID: "s", Title: "New", TitleIsCustom: true})

	saved, err := attach(t, f).SaveSession(t.Context(), session.Session{ID: "s", Title: "New"})

	require.NoError(t, err)
	require.Equal(t, "New", saved.Title)
	require.True(t, saved.TitleIsCustom)
	require.Equal(t, []map[string]any{{"id": "s", "title": "New", "custom": true}}, f.callsTo("session.rename"))
}

func TestSaveSessionReportsAFailedRename(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("session.rename", api.Session{ID: "s", Title: "New"})
	f.fail("session.rename", "gone")

	saved, err := attach(t, f).SaveSession(t.Context(), session.Session{ID: "s", Title: "New"})

	require.ErrorContains(t, err, "gone")
	require.Empty(t, saved.ID)
}

func TestListUserMessagesComeFromTheServer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("message.list_user", []api.Message{wireMessage(t, "m1", "s", "hello")})

	msgs, err := attach(t, f).ListUserMessages(t.Context(), "s")

	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.Equal(t, "hello", msgs[0].Content().Text)
}

func TestListUserMessagesReportsAFailedCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("message.list_user", "down")

	_, err := attach(t, f).ListUserMessages(t.Context(), "s")

	require.ErrorContains(t, err, "down")
}

func TestGetBranchPathReturnsTheBranchsMessages(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("message.branch_path", api.Messages{Messages: []api.Message{wireMessage(t, "m1", "s", "a"), wireMessage(t, "m2", "s", "b")}})

	msgs, err := attach(t, f).GetBranchPath(t.Context(), "m2")

	require.NoError(t, err)
	require.Equal(t, []string{"m1", "m2"}, []string{msgs[0].ID, msgs[1].ID})
}

func TestGetBranchPathReportsAFailedCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("message.branch_path", "down")

	_, err := attach(t, f).GetBranchPath(t.Context(), "m2")

	require.ErrorContains(t, err, "down")
}

func TestGetBranchPathReportsMessagesItCantDecode(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("message.branch_path", api.Messages{Messages: []api.Message{{ID: "m1", Parts: []byte(`{}`)}}})

	_, err := attach(t, f).GetBranchPath(t.Context(), "m1")

	require.ErrorContains(t, err, "decode parts of message m1")
}

func TestWriteMetadataEntryWritesOnTheCurrentLeaf(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	params := message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "note"}}}

	require.NoError(t, w.WriteMetadataEntry(t.Context(), "s", params))
	calls := f.callsTo("message.write_metadata")
	require.Len(t, calls, 1)
	require.Equal(t, "s", calls[0]["session_id"])

	params.ParentMessageID = "m1"
	require.ErrorContains(t, w.WriteMetadataEntry(t.Context(), "s", params), "leave ParentMessageID empty")
	require.Len(t, f.callsTo("message.write_metadata"), 1)
}
