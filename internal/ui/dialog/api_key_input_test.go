package dialog

import (
	"errors"
	"testing"

	"charm.land/catwalk/pkg/catwalk"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

// providerTestWorkspace records the keys it was asked to test.
type providerTestWorkspace struct {
	workspace.Workspace
	err    error
	tested []string
}

func (w *providerTestWorkspace) TestProviderAPIKey(provider catwalk.Provider, apiKey string) error {
	w.tested = append(w.tested, string(provider.ID)+":"+apiKey)
	return w.err
}

// The dialog tests a typed key through the workspace, so an attached window
// tests it on the server that will use it.
func TestAPIKeyInputVerifiesTheKeyThroughTheWorkspace(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		want APIKeyInputState
	}{
		"accepted": {want: APIKeyInputStateVerified},
		"rejected": {err: errors.New("401"), want: APIKeyInputStateError},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sty := styles.TokyoNight()
			ws := &providerTestWorkspace{err: tc.err}
			m, _ := NewAPIKeyInput(&common.Common{Styles: &sty, Workspace: ws}, false,
				catwalk.Provider{ID: "openai", Name: "OpenAI"}, config.SelectedModel{}, config.SelectedModelTypeLarge)
			m.input.SetValue("sk-typed")

			got := m.verifyAPIKey()

			require.Equal(t, ActionChangeAPIKeyState{State: tc.want}, got)
			require.Equal(t, []string{"openai:sk-typed"}, ws.tested)
		})
	}
}
