package remote_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPresenceCarriesTheClientsHerdrTabAndPane(t *testing.T) {
	t.Setenv("HERDR_TAB_ID", "tab-3")
	t.Setenv("HERDR_PANE_ID", "pane-3")
	f := newFakeServer(t)
	w := attach(t, f)

	w.SetComposerState("s1", true, false, false)

	calls := f.callsTo("client.presence")
	require.Len(t, calls, 1)
	require.Equal(t, "tab-3", calls[0]["herdr_tab_id"])
	require.Equal(t, "pane-3", calls[0]["herdr_pane_id"])
}
