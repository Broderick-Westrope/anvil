package hosts_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

var updateStart = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

const unreadable = "!"

type tick struct {
	poll bool
	at   time.Duration
}

func poll(at time.Duration) tick { return tick{poll: true, at: at} }

func check(at time.Duration) tick { return tick{at: at} }

type updateHost struct {
	mu       sync.Mutex
	hashes   []string
	busy     []bool
	blocked  []bool
	input    time.Time
	failWith error
	restarts int
	readies  []string
	at       []time.Time
	failures []string
}

func (h *updateHost) watch() hosts.UpdateWatch {
	return hosts.UpdateWatch{
		Running: "old",
		Hash: func() (string, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			next := h.hashes[0]
			if len(h.hashes) > 1 {
				h.hashes = h.hashes[1:]
			}
			if next == unreadable {
				return "", errors.New("read build ID: no such file")
			}
			return next, nil
		},
		Busy:      func() bool { return h.next(&h.busy) },
		Blocked:   func() bool { return h.next(&h.blocked) },
		LastInput: func() time.Time { return h.input },
		Restart: func(context.Context) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.restarts++
			return h.failWith
		},
		Ready: func(buildID string, restartAt time.Time) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.readies = append(h.readies, buildID)
			h.at = append(h.at, restartAt)
		},
		Failed: func(buildID, reason string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.failures = append(h.failures, buildID+": "+reason)
		},
	}
}

func (h *updateHost) next(answers *[]bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(*answers) == 0 {
		return false
	}
	next := (*answers)[0]
	if len(*answers) > 1 {
		*answers = (*answers)[1:]
	}
	return next
}

func updating(t *testing.T, h *updateHost, ticks ...tick) {
	t.Helper()
	polls := make(chan time.Time)
	checks := make(chan time.Time)
	w := h.watch()
	w.Polls = polls
	w.Checks = checks
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()
	for _, tk := range ticks {
		ch := checks
		if tk.poll {
			ch = polls
		}
		ch <- updateStart.Add(tk.at)
	}
	cancel()
	<-done
}

func TestTwoPollsAgreeingOnANewBuildRestartAQuietHost(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new", "new"}}

	updating(t, h, poll(0), poll(time.Minute))

	require.Equal(t, 1, h.restarts)
}

func TestOnePollOfANewBuildDoesNotRestart(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}}

	updating(t, h, poll(0), check(5*time.Second))

	require.Zero(t, h.restarts)
}

func TestAnExecutableStillBeingWrittenDoesNotRestart(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"part1", "part2", "new"}}

	updating(t, h, poll(0), poll(time.Minute), poll(2*time.Minute))

	require.Zero(t, h.restarts)
}

func TestTheRunningBuildDoesNotRestart(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"old", "old"}}

	updating(t, h, poll(0), poll(time.Minute))

	require.Zero(t, h.restarts)
}

func TestPollsThatCantReadTheExecutableDoNotRestart(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{unreadable, unreadable}}

	updating(t, h, poll(0), poll(time.Minute))

	require.Zero(t, h.restarts)
}

func TestABusyHostSaysTheUpdateIsReadyInsteadOfRestarting(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new", "new"}, busy: []bool{true}}

	updating(t, h, poll(0), poll(time.Minute))

	require.Zero(t, h.restarts)
	require.Equal(t, []string{"new"}, h.readies)
}

func TestAHostWithRecentClientInputSaysTheUpdateIsReady(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new", "new"}, input: updateStart.Add(time.Minute - 29*time.Second)}

	updating(t, h, poll(0), poll(time.Minute))

	require.Zero(t, h.restarts)
	require.Equal(t, []string{"new"}, h.readies)
}

func TestClientInputThirtySecondsAgoNoLongerHoldsARestart(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new", "new"}, input: updateStart.Add(time.Minute - 30*time.Second)}

	updating(t, h, poll(0), poll(time.Minute))

	require.Equal(t, 1, h.restarts)
}

func TestAHostBusyAtTheInstallRestartsOnceItGoesQuiet(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new", "new"}, busy: []bool{true, true, false}}

	updating(t, h, poll(0), poll(time.Minute), check(time.Minute+5*time.Second), check(time.Minute+10*time.Second))

	require.Equal(t, 1, h.restarts)
}

func TestAQuietCheckWithNoUpdateWaitingDoesNotRestart(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}}

	updating(t, h, check(0), poll(time.Minute), check(time.Minute+5*time.Second))

	require.Zero(t, h.restarts)
}

func TestAnInstallOverAWaitingUpdateWaitsForPollsToAgreeAgain(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new", "new", "newer-part"}, busy: []bool{true, false}}

	updating(t, h, poll(0), poll(time.Minute), poll(2*time.Minute), check(2*time.Minute+5*time.Second))

	require.Zero(t, h.restarts)
	require.Equal(t, []string{"new", ""}, h.readies, "the update half written over is no longer ready")
}

func TestABuildThatFailsItsPreflightIsNotRetried(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"bad", "bad", "bad", "bad"}, failWith: errors.New("new binary failed its check")}

	updating(t, h, poll(0), poll(time.Minute), check(time.Minute+5*time.Second), poll(2*time.Minute), poll(3*time.Minute))

	require.Equal(t, 1, h.restarts)
}

func TestABuildThatFailsItsPreflightIsNotShownAsReady(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"bad", "bad", "bad"}, busy: []bool{true, false}, failWith: errors.New("new binary failed its check")}

	updating(t, h, poll(0), poll(time.Minute), check(time.Minute+5*time.Second), poll(2*time.Minute))

	require.Equal(t, []string{"bad", ""}, h.readies)
}

func TestTheNextInstallAfterAFailedPreflightIsTried(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"bad", "bad", "fixed", "fixed"}, failWith: errors.New("new binary failed its check")}

	updating(t, h, poll(0), poll(time.Minute), poll(2*time.Minute), poll(3*time.Minute))

	require.Equal(t, 2, h.restarts)
}

func TestAHostPollsEveryMinuteAndWaitsThirtySecondsAfterInput(t *testing.T) {
	t.Parallel()
	require.Equal(t, time.Minute, hosts.UpdatePoll)
	require.Equal(t, 5*time.Second, hosts.UpdateCheck)
	require.Equal(t, 30*time.Second, hosts.InputQuiet)
}

func TestAFailedRestartSaysWhy(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"bad", "bad"}, failWith: errors.New("new binary failed its check: exit status 1")}

	updating(t, h, poll(0), poll(time.Minute))

	require.Equal(t, []string{"bad: new binary failed its check: exit status 1"}, h.failures)
}

func TestAFailedBuildIsRetriedOnceAfterAWhile(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"bad"}, failWith: errors.New("new binary failed its check")}

	ticks := []tick{}
	for m := range 40 {
		ticks = append(ticks, poll(time.Duration(m)*time.Minute))
	}
	updating(t, h, ticks...)

	require.Equal(t, 2, h.restarts, "one retry after %s, then never again", hosts.UpdateRetry)
}

func TestAFailedBuildIsRetriedAsSoonAsTheRetryWaitHasPassed(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"bad"}, failWith: errors.New("new binary failed its check")}

	updating(t, h, poll(0), poll(time.Minute), poll(time.Minute+hosts.UpdateRetry))

	require.Equal(t, 2, h.restarts)
}

func TestANewBuildClearsTheLastOnesFailure(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"bad", "bad", "fixed", "fixed"}, busy: []bool{false, true}, failWith: errors.New("new binary failed its check")}

	updating(t, h, poll(0), poll(time.Minute), poll(2*time.Minute), poll(3*time.Minute))

	require.Equal(t, []string{"bad: new binary failed its check", ": "}, h.failures)
}

func TestABusyHostRestartsOnceTheUpdateHasWaitedItsDelay(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}, busy: []bool{true}}
	agreed := time.Minute

	updating(t, h, poll(0), poll(agreed), check(agreed+hosts.UpdateDelay-time.Second), check(agreed+hosts.UpdateDelay))

	require.Equal(t, 1, h.restarts)
}

func TestABusyHostSaysWhenItWillRestartByItself(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}, busy: []bool{true}}

	updating(t, h, poll(0), poll(time.Minute), check(time.Minute+5*time.Second))

	require.Zero(t, h.restarts)
	require.Equal(t, []string{"new"}, h.readies, "a held update is published once, not every check")
	require.Equal(t, []time.Time{updateStart.Add(time.Minute + hosts.UpdateDelay)}, h.at)
}

func TestAnIdleHostHeldByInputSaysNoTime(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}, input: updateStart.Add(time.Minute)}

	updating(t, h, poll(0), poll(time.Minute))

	require.Equal(t, []string{"new"}, h.readies)
	require.Equal(t, []time.Time{{}}, h.at)
}

func TestARunningShellHoldsARestartPastTheDelay(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}, busy: []bool{true}, blocked: []bool{true, true, false}}
	agreed := time.Minute

	updating(t, h, poll(0), poll(agreed), check(agreed+hosts.UpdateDelay+time.Minute))
	require.Zero(t, h.restarts)
	require.Equal(t, []time.Time{updateStart.Add(agreed + hosts.UpdateDelay)}, h.at, "a shell shows the time already passed")

	h2 := &updateHost{hashes: []string{"new"}, busy: []bool{true}, blocked: []bool{true, true, false}}
	updating(t, h2, poll(0), poll(agreed), check(agreed+hosts.UpdateDelay+time.Minute), check(agreed+hosts.UpdateDelay+time.Minute+5*time.Second))
	require.Equal(t, 1, h2.restarts, "the host restarts once the shell ends")
}

func TestAShellHoldsAnIdleHostToo(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}, blocked: []bool{true}}

	updating(t, h, poll(0), poll(time.Minute), check(time.Minute+hosts.UpdateDelay))

	require.Zero(t, h.restarts)
	require.Equal(t, []time.Time{{}}, h.at, "an idle host restarts as soon as the shell ends, so it names no time")
}

func TestAHostStoppingMidRestartReportsNoFailure(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}, failWith: fmt.Errorf("the host stopped during its restart: %w", context.Canceled)}

	updating(t, h, poll(0), poll(time.Minute))

	require.Equal(t, 1, h.restarts)
	require.Empty(t, h.failures)
}

func TestRecentInputHoldsABusyHostPastTheDelay(t *testing.T) {
	t.Parallel()
	agreed := time.Minute
	h := &updateHost{hashes: []string{"new"}, busy: []bool{true}, input: updateStart.Add(agreed + hosts.UpdateDelay - time.Second)}

	updating(t, h, poll(0), poll(agreed), check(agreed+hosts.UpdateDelay))

	require.Zero(t, h.restarts)
}

func TestAnotherInstallRestartsTheDelay(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new", "new", "newer"}, busy: []bool{true}}

	updating(t, h,
		poll(0), poll(time.Minute), poll(2*time.Minute), poll(3*time.Minute),
		check(time.Minute+hosts.UpdateDelay), check(3*time.Minute+hosts.UpdateDelay-time.Second))
	require.Zero(t, h.restarts, "the delay counts from when polls agreed on the newer build")

	h2 := &updateHost{hashes: []string{"new", "new", "newer"}, busy: []bool{true}}
	updating(t, h2, poll(0), poll(time.Minute), poll(2*time.Minute), poll(3*time.Minute), check(3*time.Minute+hosts.UpdateDelay))
	require.Equal(t, 1, h2.restarts)
}

func TestAFailedDrainIsNotTriedAgainUntilTheRetryWait(t *testing.T) {
	t.Parallel()
	h := &updateHost{hashes: []string{"new"}, failWith: errors.New("the restart's drain failed: save marker")}

	updating(t, h, poll(0), poll(time.Minute), check(time.Minute+5*time.Second), poll(2*time.Minute), check(2*time.Minute+5*time.Second))

	require.Equal(t, 1, h.restarts)
	require.Equal(t, []string{"new: the restart's drain failed: save marker"}, h.failures)
}

func TestAnUpdateWaitsFiveMinutesForABusyHost(t *testing.T) {
	t.Parallel()
	require.Equal(t, 5*time.Minute, hosts.UpdateDelay)
}
