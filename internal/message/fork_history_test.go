package message_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/message"
)

// A database from before workflows were removed can hold forks, whose
// copies of their source's prompts keep the source's times. Prompt history
// lists each prompt once.
func TestAnOldForksCopiesArentListedAgainInPromptHistory(t *testing.T) {
	t.Parallel()

	conn, err := db.Connect(t.Context(), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	q := db.New(conn)
	svc := message.NewService(q, message.WithConn(conn))
	newSession := func() string {
		s, err := q.CreateSession(t.Context(), db.CreateSessionParams{ID: uuid.NewString(), Title: "s"})
		require.NoError(t, err)
		return s.ID
	}
	add := func(sessionID, parent, text string) message.Message {
		m, err := svc.Create(t.Context(), sessionID, message.CreateMessageParams{
			Role: message.User, ParentMessageID: parent, Parts: []message.ContentPart{message.TextContent{Text: text}},
		})
		require.NoError(t, err)
		return m
	}

	source := newSession()
	asked := add(source, "", "asked once")
	fork := newSession()
	copied := add(fork, "", "asked once")
	_, err = conn.ExecContext(t.Context(), `UPDATE messages SET created_at = ? WHERE id = ?`, asked.CreatedAt-100, copied.ID)
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), `UPDATE sessions SET forked_from_message_id = ?, created_at = ? WHERE id = ?`, asked.ID, asked.CreatedAt-50, fork)
	require.NoError(t, err)
	add(fork, copied.ID, "typed to the builder")

	history, err := svc.ListUserMessagesByWorkingDir(t.Context(), "")
	require.NoError(t, err)
	var texts []string
	for _, m := range history {
		texts = append(texts, m.Content().Text)
	}
	require.ElementsMatch(t, []string{"asked once", "typed to the builder"}, texts)
}
