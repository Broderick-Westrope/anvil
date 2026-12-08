package shell_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

func TestScopeEnv(t *testing.T) {
	t.Parallel()
	env := []string{"HERDR_PANE_ID=p1", "HOME=/home/me", "HERDR_SOCKET_PATH=/s", "ANVIL_HERDR_REPORTING=1"}
	tests := map[string]struct {
		isolated bool
		want     []string
	}{
		"an ordinary session": {want: env},
		"an isolated session": {isolated: true, want: []string{"HOME=/home/me", "ANVIL_HERDR_REPORTING=1"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tt.isolated {
				ctx = shell.WithIsolatedEnv(ctx, "lead-1")
			}
			require.Equal(t, tt.want, shell.ScopeEnv(ctx, env))
		})
	}
}

func TestIsolatedEnvRoot(t *testing.T) {
	t.Parallel()
	require.Empty(t, shell.IsolatedEnvRoot(t.Context()))
	require.Equal(t, "lead-1", shell.IsolatedEnvRoot(shell.WithIsolatedEnv(t.Context(), "lead-1")))
}
