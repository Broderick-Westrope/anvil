package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/stretchr/testify/require"
)

func chiefWakerFixture(t *testing.T) *wakerFixture {
	t.Helper()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, func() string { return topSession })
	return f
}

func TestJobWaker_AnIdleSessionIsOfferedACompaction(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)

	f.checkNow(t, topSession)

	require.Equal(t, []string{topSession}, f.agent.compactions())
}

func TestJobWaker_AStandaloneChiefOpenInTheTUIIsOfferedACompaction(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.SetComposerState(topSession, true, false, false)

	f.checkNow(t, topSession)

	require.Equal(t, []string{topSession}, f.agent.compactions())
}

func TestJobWaker_ANoticeWakesTheChiefRatherThanCompactingIt(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	f.complete("J-top", topSession)

	_, wakes := f.checkNow(t, topSession)

	require.Equal(t, 1, wakes)
	require.Empty(t, f.agent.compactions())
}

func TestJobWaker_AChiefNotYetDueIsOfferedOneAgainWhenItIs(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	clock := useFakeClock(f)
	f.agent.mu.Lock()
	f.agent.compact = func(context.Context, string) (time.Time, error) {
		return clock.Now().Add(5 * time.Minute), nil
	}
	f.agent.mu.Unlock()
	f.startLoop(t)

	require.Eventually(t, func() bool { return len(f.agent.compactions()) == 1 }, 5*time.Second, time.Millisecond)
	clock.advance(4 * time.Minute)
	require.Never(t, func() bool { return len(f.agent.compactions()) > 1 }, 50*time.Millisecond, time.Millisecond)
	clock.advance(time.Minute)
	require.Eventually(t, func() bool { return len(f.agent.compactions()) == 2 }, 5*time.Second, time.Millisecond)
}

func TestJobWaker_TypingStopsTheChiefsCompaction(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	started := make(chan struct{})
	stopped := make(chan struct{})
	f.agent.compact = func(ctx context.Context, _ string) (time.Time, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return time.Time{}, ctx.Err()
	}
	f.waker.SetClientPresence("gui", topSession, Presence{Open: true})
	f.waker.check(t.Context(), topSession)
	<-started

	f.waker.SetClientPresence("gui", topSession, Presence{Open: true, HasDraft: true})

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("typing didn't stop the compaction")
	}
}

func TestJobWaker_TheChiefIsNotCompactedWhileTheUserTypes(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	f.waker.SetClientPresence("gui", topSession, Presence{Open: true, HasDraft: true})

	f.checkNow(t, topSession)

	require.Empty(t, f.agent.compactions())
}

func TestJobWaker_AnotherSessionsCheckKeepsTheChiefsTimer(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	clock := useFakeClock(f)
	f.agent.compact = func(_ context.Context, sessionID string) (time.Time, error) {
		if sessionID == topSession {
			return clock.Now().Add(5 * time.Minute), nil
		}
		return time.Time{}, nil
	}
	f.waker.SetComposerState(siblingSession, true, false, false)

	f.checkNow(t, topSession)
	f.checkNow(t, siblingSession)
	clock.advance(5 * time.Minute)

	require.True(t, f.triggered(topSession), "the chief is checked again once it's due")
}

func TestJobWaker_ANoticeWhoseWakeIsRefusedStillLetsTheChiefCompact(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	f.agent.refuse = true
	f.complete("J-top", topSession)

	f.checkNow(t, topSession)

	require.Equal(t, []string{topSession}, f.agent.compactions())
}

func TestJobWaker_FinishingADraftCountsAsActivity(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	clock := useFakeClock(f)
	f.waker.SetClientPresence("gui", topSession, Presence{Open: true, HasDraft: true})
	clock.advance(7 * time.Minute)
	f.waker.SetClientPresence("gui", topSession, Presence{Open: true})

	f.checkNow(t, topSession)

	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	require.Equal(t, []time.Time{clock.Now()}, f.agent.activeAt)
}

func TestJobWaker_NoCompactionIsOfferedWhileAWakeRunsOrAfterClose(t *testing.T) {
	t.Parallel()
	tests := map[string]func(w *jobWaker){
		"a wake in flight": func(w *jobWaker) {
			w.mu.Lock()
			w.inflight[topSession] = true
			w.mu.Unlock()
		},
		"closed": func(w *jobWaker) { w.close() },
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := chiefWakerFixture(t)
			setup(f.waker)

			f.waker.offerCompaction(t.Context(), f.agent, topSession)
			require.True(t, f.waker.wait(t.Context()))

			require.Empty(t, f.agent.compactions())
		})
	}
}

func TestJobWaker_ACompactionStoppedByCloseIsNotOfferedAgain(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	started := make(chan struct{})
	f.agent.compact = func(ctx context.Context, _ string) (time.Time, error) {
		close(started)
		<-ctx.Done()
		return time.Time{}, ctx.Err()
	}
	f.waker.check(t.Context(), topSession)
	<-started

	f.waker.close()
	require.True(t, f.waker.wait(t.Context()))

	require.False(t, f.triggered(topSession))
}

func TestJobWaker_ACompactionWithNothingDueLaterSetsNoTimer(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	clock := useFakeClock(f)

	f.checkNow(t, topSession)

	clock.mu.Lock()
	defer clock.mu.Unlock()
	require.Empty(t, clock.timers)
}

func TestJobWaker_ClosingStopsTheTimerThatWouldOfferACompactionAgain(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	clock := useFakeClock(f)
	f.agent.compact = func(_ context.Context, sessionID string) (time.Time, error) {
		if sessionID == topSession {
			return clock.Now().Add(5 * time.Minute), nil
		}
		return time.Time{}, nil
	}
	f.waker.SetComposerState(siblingSession, true, false, false)
	f.checkNow(t, siblingSession)
	f.checkNow(t, topSession)

	f.waker.close()
	clock.advance(5 * time.Minute)

	require.False(t, f.triggered(topSession))
}

func TestJobWaker_AFinishedDraftCountsForEveryLaterCompaction(t *testing.T) {
	t.Parallel()
	f := chiefWakerFixture(t)
	clock := useFakeClock(f)
	f.waker.SetClientPresence("gui", topSession, Presence{Open: true, HasDraft: true})
	clock.advance(7 * time.Minute)
	f.waker.SetClientPresence("gui", topSession, Presence{Open: true})

	f.checkNow(t, topSession)
	f.checkNow(t, topSession)

	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	require.Equal(t, []time.Time{clock.Now(), clock.Now()}, f.agent.activeAt)
}

// Swaps the default logger, so not parallel.
func TestJobWaker_LogsOnlyAnIdleCompactionThatFailedUnexpectedly(t *testing.T) {
	tests := map[string]struct {
		err     error
		wantLog bool
	}{
		"compacted":           {},
		"session busy":        {err: agent.ErrSessionBusy},
		"cancelled":           {err: context.Canceled},
		"anything else fails": {err: errors.New("provider down"), wantLog: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			logs := capturedLogs(t)
			f := chiefWakerFixture(t)
			f.agent.compact = func(context.Context, string) (time.Time, error) { return time.Time{}, tc.err }

			f.checkNow(t, topSession)

			require.Equal(t, []string{topSession}, f.agent.compactions())
			require.Equal(t, tc.wantLog, strings.Contains(logs(), "Idle compaction failed"), logs())
		})
	}
}
