package apiserver

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTheDerivedPublisherSweepsEveryHalfMinute(t *testing.T) {
	t.Parallel()
	require.Equal(t, 30*time.Second, derivedSweep, "the sweep catches what no event announces without busying the server")
}

func TestTheDerivedPublisherReReadsRunningJobsEveryFiveSeconds(t *testing.T) {
	t.Parallel()
	require.Equal(t, 5*time.Second, derivedJobs, "a short job's start and end show without a re-read every second")
}
