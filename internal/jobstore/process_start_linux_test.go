package jobstore

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStartTokenOnLinux(t *testing.T) {
	t.Parallel()
	require.NotZero(t, bootSalt, "the boot ID is readable")
	token, ok := StartToken(os.Getpid())
	require.True(t, ok)
	require.NotZero(t, token)
	_, ok = StartToken(-1)
	require.False(t, ok)
}
