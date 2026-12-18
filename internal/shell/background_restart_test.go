package shell

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKillForRestartTellsTheJobsSessionItEndedForARestart(t *testing.T) {
	t.Parallel()
	m := newBackgroundShellManager()
	sink := newFakeSink()
	m.SetEventSink(sink)
	bs, err := m.Start(t.Context(), t.TempDir(), nil, "sleep 30", "")
	require.NoError(t, err)
	_, err = m.Publish(t.Context(), bs.ID(), PublishOptions{SessionID: "s", Origin: OriginExplicit})
	require.NoError(t, err)

	exited, abandoned := m.KillForRestart(t.Context())

	require.Equal(t, []string{bs.ID()}, exited)
	require.Empty(t, abandoned)
	call := sink.next(t)
	require.Equal(t, "completed", call.kind)
	require.Equal(t, EndRestart, call.info.EndReason)
	require.Equal(t, "killed for an Anvil restart", JobOutcome(call.info))
}
