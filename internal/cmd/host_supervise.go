package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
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

// errStandalone is returned when the user chose to run without a host.
var errStandalone = errors.New("continue standalone")

// hostReach is how a client reaches its host at startup.
type hostReach struct {
	ensure  func(ctx context.Context) (api.Endpoint, error)
	starts  *hostStarts
	logPath string
	out     io.Writer
	confirm func(question string) bool
}

// reach returns the host's endpoint, starting the host again after a
// crash on start until starts are failing. Then, or when a start times
// out, it shows the start log's tail and offers to run standalone,
// returning errStandalone for a yes.
func (r hostReach) reach(ctx context.Context) (api.Endpoint, error) {
	for {
		ep, err := r.ensure(ctx)
		if err == nil {
			return ep, nil
		}
		crashed := errors.Is(err, hosts.ErrStartFailed)
		if crashed && !r.starts.failing() {
			continue
		}
		if !crashed && !errors.Is(err, hosts.ErrStartTimeout) {
			return api.Endpoint{}, err
		}
		_, _ = fmt.Fprintf(r.out, "%v\n\nLast lines of %s:\n%s\n\n", err, r.logPath, startLogTail(r.logPath))
		if r.confirm("Continue without a host, in this window only?") {
			return api.Endpoint{}, errStandalone
		}
		return api.Endpoint{}, err
	}
}

// promptConfirm asks a yes/no question on out, reading the answer from in.
func promptConfirm(in io.Reader, out io.Writer) func(question string) bool {
	return func(question string) bool {
		_, _ = fmt.Fprintf(out, "%s [y/N] ", question)
		answer, _ := bufio.NewReader(in).ReadString('\n')
		answer = strings.ToLower(strings.TrimSpace(answer))
		return answer == "y" || answer == "yes"
	}
}
