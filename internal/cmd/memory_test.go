package cmd

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIdleMemoryIsReleasedAfterStartupAndThenPeriodically(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	var frees atomic.Int32

	go releaseMemoryPeriodically(ctx, 10*time.Millisecond, 20*time.Millisecond, func() { frees.Add(1) })

	require.Eventually(t, func() bool { return frees.Load() >= 3 }, 2*time.Second, time.Millisecond)
	cancel()
	settled := frees.Load()
	time.Sleep(60 * time.Millisecond)
	require.LessOrEqual(t, frees.Load(), settled+1)
}

func TestIdleMemoryIsReleasedTenSecondsInAndEveryTwoMinutes(t *testing.T) {
	t.Parallel()
	require.Equal(t, 10*time.Second, memoryReleaseAfter)
	require.Equal(t, 2*time.Minute, memoryReleaseEvery)
}
