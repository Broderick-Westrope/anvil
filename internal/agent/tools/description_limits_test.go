package tools

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestToolDescriptionsRenderLimits(t *testing.T) {
	t.Parallel()

	require.Contains(t, jobOutputDescription(), "for 14 days")
	require.Contains(t, NewWebFetchTool(t.TempDir(), nil).Info().Description, "(>50KB)")
	require.NotContains(t, bashDescription(false), "Ripgrep", "tests run without rg, so the bash description must not claim it")
}
