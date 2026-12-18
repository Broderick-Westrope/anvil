package cmd

import (
	"context"
	"runtime/debug"
	"time"
)

const (
	memoryReleaseAfter = 10 * time.Second
	memoryReleaseEvery = 2 * time.Minute
	attachedGCPercent  = 50
)

// releaseIdleMemory hands the Go heap's idle pages back to the OS once
// startup settles and then every few minutes, since every window, client
// and host pays for them.
func releaseIdleMemory(ctx context.Context) {
	go releaseMemoryPeriodically(ctx, memoryReleaseAfter, memoryReleaseEvery, debug.FreeOSMemory)
}

func releaseMemoryPeriodically(ctx context.Context, after, every time.Duration, free func()) {
	timer := time.NewTimer(after)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			free()
			timer.Reset(every)
		}
	}
}
