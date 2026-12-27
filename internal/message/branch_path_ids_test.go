package message

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

// branchPage makes the service read a branch's IDs page messages at a
// time.
func branchPage(page int64) ServiceOption {
	return func(s *service) { s.branchPage = page }
}

func TestBranchPathIDsReadsAPathDeeperThanAPage(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		depth int
		page  int64
	}{
		"several pages and a part": {depth: 7, page: 3},
		"whole pages":              {depth: 6, page: 3},
		"one page":                 {depth: 3, page: 3},
		"less than a page":         {depth: 2, page: 3},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, sessionID := newTestService(t, branchPage(tc.page))
			var want []string
			parent := ""
			for range tc.depth {
				m, err := svc.Create(t.Context(), sessionID, CreateMessageParams{
					Role: User, ParentMessageID: parent, Parts: []ContentPart{TextContent{Text: "x"}},
				})
				require.NoError(t, err)
				want = append(want, m.ID)
				parent = m.ID
			}

			got, err := svc.GetBranchPathIDs(t.Context(), parent)

			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

func TestBranchPathIDsStopsAtACycle(t *testing.T) {
	t.Parallel()
	conn, err := db.Connect(t.Context(), t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	q := db.New(conn)
	sess, err := session.NewService(q, conn).Create(t.Context(), "test", t.TempDir())
	require.NoError(t, err)
	svc := NewService(q, WithConn(conn), branchPage(2))
	var ids []string
	parent := ""
	for range 3 {
		m, err := svc.Create(t.Context(), sess.ID, CreateMessageParams{
			Role: User, ParentMessageID: parent, Parts: []ContentPart{TextContent{Text: "x"}},
		})
		require.NoError(t, err)
		ids = append(ids, m.ID)
		parent = m.ID
	}
	_, err = conn.ExecContext(t.Context(), `UPDATE messages SET parent_message_id = ? WHERE id = ?`, ids[2], ids[0])
	require.NoError(t, err)

	got, err := svc.GetBranchPathIDs(t.Context(), ids[2])

	require.NoError(t, err)
	require.Equal(t, ids, got)
}
