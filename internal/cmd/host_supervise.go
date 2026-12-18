package cmd

import (
	"os"
	"strings"
	"sync"
	"time"
)

// A host this client started that dies within quickDeath has failed to
// start; maxFailedStarts of those within failedStartWindow mean the host
// can't start.
const (
	quickDeath        = time.Minute
	failedStartWindow = 10 * time.Minute
	maxFailedStarts   = 3
)

// hostStarts counts this client's failed host starts.
type hostStarts struct {
	now func() time.Time

	mu     sync.Mutex
	failed []time.Time
}

func newHostStarts(now func() time.Time) *hostStarts {
	return &hostStarts{now: now}
}

// exited notes that a host this client started at startedAt has exited.
func (s *hostStarts) exited(startedAt time.Time) {
	now := s.now()
	if now.Sub(startedAt) >= quickDeath {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = append(s.failed, now)
}

// failing reports whether too many starts failed lately to try again.
func (s *hostStarts) failing() bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	recent := 0
	for _, t := range s.failed {
		if now.Sub(t) < failedStartWindow {
			recent++
		}
	}
	return recent >= maxFailedStarts
}

// startLogTailLines is how much of a host's start log a client shows.
const startLogTailLines = 20

// startLogTail returns the last lines of a host's start log, or nothing
// when it can't be read.
func startLogTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-startLogTailLines):], "\n")
}
