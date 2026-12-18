package workspace_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

func TestSessionAncestorsWalksToTheRoot(t *testing.T) {
	f := branchfixture.New(t)
	root, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	child, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", root.ID, "Fix the leak")
	require.NoError(t, err)
	grandchild, err := f.Sessions.CreateTaskSession(f.Context, "msg-2$$call-2", child.ID, "Find the leak")
	require.NoError(t, err)
	w := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions}, f.Config)

	tests := map[string]struct {
		sessionID string
		want      []string
	}{
		"nearest first":           {sessionID: grandchild.ID, want: []string{child.ID, root.ID}},
		"a root has no ancestors": {sessionID: root.ID, want: nil},
		"an unknown session":      {sessionID: "missing", want: nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tt.want, w.SessionAncestors(f.Context, tt.sessionID))
		})
	}
}
