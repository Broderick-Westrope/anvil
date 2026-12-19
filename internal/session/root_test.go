package session_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/session"
)

type parents map[string]string

func (p parents) of(_ context.Context, sessionID string) (string, error) {
	parent, ok := p[sessionID]
	if !ok {
		return "", errors.New("no such session")
	}
	return parent, nil
}

func TestRootOf(t *testing.T) {
	t.Parallel()
	tree := parents{"root": "", "child": "root", "grandchild": "child", "orphan": "gone", "a": "b", "b": "a"}
	tests := map[string]struct {
		sessionID string
		want      string
	}{
		"a top-level session is its own root": {sessionID: "root", want: "root"},
		"a descendant walks to the top":       {sessionID: "grandchild", want: "root"},
		"an unreadable parent has no root":    {sessionID: "orphan", want: ""},
		"a looping chain has no root":         {sessionID: "a", want: ""},
		"an unknown session has no root":      {sessionID: "nope", want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, session.RootOf(t.Context(), tree.of, tc.sessionID))
		})
	}
}

func TestAncestorsListsParentsNearestFirstAsFarAsTheyRead(t *testing.T) {
	t.Parallel()
	tree := parents{"root": "", "child": "root", "grandchild": "child", "orphan": "gone"}

	require.Equal(t, []string{"child", "root"}, session.Ancestors(t.Context(), tree.of, "grandchild"))
	require.Empty(t, session.Ancestors(t.Context(), tree.of, "root"))
	require.Equal(t, []string{"gone"}, session.Ancestors(t.Context(), tree.of, "orphan"))
}
