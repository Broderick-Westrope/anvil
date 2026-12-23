package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInitSendsItsPromptAsNotTyped(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)

	for _, msg := range cmdMsgs(f.u.initializeProject()) {
		_, cmd := f.u.Update(msg)
		cmdMsgs(cmd)
	}

	require.Len(t, f.ws.inputs, 1)
	require.Equal(t, "Initialize tally", f.ws.inputs[0].Text)
	require.True(t, f.ws.inputs[0].Untyped, "Anvil wrote /init's prompt, not the user")
}
