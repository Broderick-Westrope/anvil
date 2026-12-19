package cmd

import (
	"context"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
	"github.com/stretchr/testify/require"
)

func TestAHostAdmitsItsRecoveryBeforeWakesOrClients(t *testing.T) {
	t.Parallel()
	var steps []string
	open := hostOpen{
		recover: func(context.Context) { steps = append(steps, "recover") },
		wake:    func() { steps = append(steps, "wake") },
		listen: func() (*apiserver.Listening, error) {
			steps = append(steps, "listen")
			return &apiserver.Listening{}, nil
		},
	}

	_, err := open.run(t.Context())

	require.NoError(t, err)
	require.Equal(t, []string{"recover", "wake", "listen"}, steps)
}
