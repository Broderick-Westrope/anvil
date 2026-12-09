package message_test

import (
	"testing"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func TestNoticeSourcesRoundTripAndStayOutOfTheModelsContext(t *testing.T) {
	t.Parallel()

	svc, _, sessionID := newTestService(t)
	sources := message.NoticeSourcesContent{
		Sources: []message.NoticeSource{
			{ID: "msg$$call-1", Start: "tool-msg", Kind: message.NoticeSourceResult, Text: "- Subagent fixer-1 completed:\n  done"},
			{ID: "00A", Kind: message.NoticeSourceJob, Text: "- Job 00A completed, exit 0 (1s): make."},
		},
		Carried: true,
	}
	created, err := svc.Create(t.Context(), sessionID, message.CreateMessageParams{
		Role:        message.User,
		MessageType: message.MessageTypeJobEvent,
		Parts:       []message.ContentPart{message.TextContent{Text: "<system_reminder>notice</system_reminder>"}, sources},
	})
	require.NoError(t, err)

	got, err := svc.Get(t.Context(), created.ID)
	require.NoError(t, err)
	gotSources, ok := got.NoticeSources()
	require.True(t, ok)
	require.Equal(t, sources, gotSources)

	ai := got.ToAIMessage()
	require.Len(t, ai, 1)
	require.Equal(t, []fantasy.MessagePart{fantasy.TextPart{Text: "<system_reminder>notice</system_reminder>"}}, ai[0].Content)
}

func TestAMessageWithoutNoticeSourcesHasNone(t *testing.T) {
	t.Parallel()
	msg := message.Message{Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}
	_, ok := msg.NoticeSources()
	require.False(t, ok)
}

func TestBranchPathIDsListsThePathOldestFirst(t *testing.T) {
	t.Parallel()
	svc, _, sessionID := newTestService(t)
	create := func(parent string) string {
		m, err := svc.Create(t.Context(), sessionID, message.CreateMessageParams{
			Role: message.User, ParentMessageID: parent, Parts: []message.ContentPart{message.TextContent{Text: "x"}},
		})
		require.NoError(t, err)
		return m.ID
	}
	root := create("")
	left := create(root)
	create(root)
	leaf := create(left)

	ids, err := svc.GetBranchPathIDs(t.Context(), leaf)
	require.NoError(t, err)
	require.Equal(t, []string{root, left, leaf}, ids)
}
