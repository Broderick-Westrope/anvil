package message_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/stretchr/testify/require"
)

func TestCreateClaimedStoresWhatTheClaimRendered(t *testing.T) {
	t.Parallel()
	svc, q, sessionID := newTestService(t)

	msg, err := svc.CreateClaimed(t.Context(), sessionID, message.CreateMessageParams{Role: message.User, MessageType: message.MessageTypeJobEvent},
		func(context.Context, *sql.Tx) ([]message.ContentPart, error) {
			return []message.ContentPart{message.TextContent{Text: "notice"}}, nil
		})
	require.NoError(t, err)
	require.Equal(t, "notice", msg.Content().Text)
	sess, err := q.GetSessionByID(t.Context(), sessionID)
	require.NoError(t, err)
	require.Equal(t, msg.ID, sess.LeafMessageID.String)
}

func TestCreateClaimedWithNothingClaimedCreatesNothing(t *testing.T) {
	t.Parallel()
	svc, _, sessionID := newTestService(t)

	_, err := svc.CreateClaimed(t.Context(), sessionID, message.CreateMessageParams{Role: message.User},
		func(context.Context, *sql.Tx) ([]message.ContentPart, error) { return nil, nil })
	require.ErrorIs(t, err, message.ErrNothingClaimed)
	msgs, err := svc.List(t.Context(), sessionID)
	require.NoError(t, err)
	require.Empty(t, msgs)
}

func TestCreateClaimedRollsBackTheClaimOnFailure(t *testing.T) {
	t.Parallel()
	svc, q, sessionID := newTestService(t)
	sentinel := errors.New("boom")

	_, err := svc.CreateClaimed(t.Context(), sessionID, message.CreateMessageParams{Role: message.User},
		func(ctx context.Context, tx *sql.Tx) ([]message.ContentPart, error) {
			_, err := tx.ExecContext(ctx, "UPDATE sessions SET title = 'claimed' WHERE id = ?", sessionID)
			require.NoError(t, err)
			return nil, sentinel
		})
	require.ErrorIs(t, err, sentinel)
	sess, err := q.GetSessionByID(t.Context(), sessionID)
	require.NoError(t, err)
	require.NotEqual(t, "claimed", sess.Title)
}

func TestCreateClaimedAtLeafRollsBackTheClaimWhenTheLeafMoved(t *testing.T) {
	t.Parallel()
	svc, q, sessionID := newTestService(t)
	first, err := svc.Create(t.Context(), sessionID, message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "a"}}})
	require.NoError(t, err)
	_, err = svc.Create(t.Context(), sessionID, message.CreateMessageParams{Role: message.User, ParentMessageID: first.ID, Parts: []message.ContentPart{message.TextContent{Text: "b"}}})
	require.NoError(t, err)

	_, err = svc.CreateClaimedAtLeaf(t.Context(), sessionID, first.ID, message.CreateMessageParams{Role: message.User, MessageType: message.MessageTypeJobEvent},
		func(ctx context.Context, tx *sql.Tx) ([]message.ContentPart, error) {
			_, err := tx.ExecContext(ctx, "UPDATE sessions SET title = 'claimed' WHERE id = ?", sessionID)
			require.NoError(t, err)
			return []message.ContentPart{message.TextContent{Text: "notice"}}, nil
		})
	require.ErrorIs(t, err, message.ErrLeafMoved)
	sess, err := q.GetSessionByID(t.Context(), sessionID)
	require.NoError(t, err)
	require.NotEqual(t, "claimed", sess.Title)
}

func TestCreateClaimedAtLeafStoresUnderTheLeaf(t *testing.T) {
	t.Parallel()
	svc, _, sessionID := newTestService(t)
	first, err := svc.Create(t.Context(), sessionID, message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "a"}}})
	require.NoError(t, err)

	msg, err := svc.CreateClaimedAtLeaf(t.Context(), sessionID, first.ID, message.CreateMessageParams{Role: message.User, MessageType: message.MessageTypeJobEvent},
		func(context.Context, *sql.Tx) ([]message.ContentPart, error) {
			return []message.ContentPart{message.TextContent{Text: "notice"}}, nil
		})
	require.NoError(t, err)
	require.Equal(t, first.ID, msg.ParentMessageID)
}

func TestListByTypeReturnsTheSessionsMessagesOfOneTypeOldestFirst(t *testing.T) {
	t.Parallel()
	svc, _, sessionID := newTestService(t)
	var want []string
	parent := ""
	for i, typ := range []message.MessageType{message.MessageTypeJobEvent, message.MessageTypeMessage, message.MessageTypeJobEvent} {
		m, err := svc.Create(t.Context(), sessionID, message.CreateMessageParams{Role: message.User, MessageType: typ, ParentMessageID: parent, Parts: []message.ContentPart{message.TextContent{Text: string(rune('a' + i))}}})
		require.NoError(t, err)
		parent = m.ID
		if typ == message.MessageTypeJobEvent {
			want = append(want, m.ID)
		}
	}

	got, err := svc.ListByType(t.Context(), sessionID, message.MessageTypeJobEvent)
	require.NoError(t, err)
	var ids []string
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	require.Equal(t, want, ids)
}
