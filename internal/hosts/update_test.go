package hosts_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/stretchr/testify/require"
)

var updateStart = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

// tick is one poll of the executable's hash, or one quiet check, at an
// offset from updateStart.
type tick struct {
	poll bool
	at   time.Duration
}

func poll(at time.Duration) tick { return tick{poll: true, at: at} }

func check(at time.Duration) tick { return tick{at: at} }

// updateHost is a host whose executable hashes to each of hashes in turn,
// recording the restarts and update_ready builds the watch asks for.
type updateHost struct {
	mu       sync.Mutex
	hashes   []string
	busy     []bool
	input    time.Time
	failWith error
	restarts int
	readies  []string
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
			return next, nil
		},
		Busy: func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.busy) == 0 {
				return false
			}
			next := h.busy[0]
			if len(h.busy) > 1 {
				h.busy = h.busy[1:]
			}
			return next
		},
		LastInput: func() time.Time { return h.input },
		Restart: func(context.Context) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.restarts++
			return h.failWith
		},
		Ready: func(buildID string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.readies = append(h.readies, buildID)
		},
	}
}

// updating runs h's watch through ticks and returns once it has handled
// them all.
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
