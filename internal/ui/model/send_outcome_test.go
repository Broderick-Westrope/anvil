package model

import (
	"fmt"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/stretchr/testify/require"
)

func TestARunStoppedForARestartIsNotReportedAsAFailure(t *testing.T) {
	t.Parallel()
	f := newUIFixture(t)
	f.ws.runErr = fmt.Errorf("run: %w", workspace.ErrRestarting)
	type failed struct{ reason string }

	cmd, consumed := uiHost{f.u}.SubmitInputOr(agent.QueuedInput{Text: "hello"}, func(reason string) tea.Msg { return failed{reason} })

	require.True(t, consumed)
	for _, msg := range cmdMsgs(cmd) {
		if done, ok := msg.(sendDoneMsg); ok {
			msg = done.inner
		}
		require.NotEqual(t, failed{"run: " + workspace.ErrRestarting.Error()}, msg)
		if info, ok := msg.(util.InfoMsg); ok {
			require.NotEqual(t, util.InfoTypeError, info.Type, info.Msg)
		}
	}
	require.Equal(t, []string{"hello"}, f.ws.runs)
}
