package apiserver

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEditorProcessNames(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"Code Helper (Plu": true, "Code": true, "code": true, "Cursor Helper (P": true, "cursor": true,
		"zsh": false, "anvil": false, "Slack Helper": false, "codex": false, "codesearch": false, "Code Helper": true,
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, want, isEditor(name))
		})
	}
}
