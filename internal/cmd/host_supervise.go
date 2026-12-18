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

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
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
	ep, err := ensureRetrying(ctx, r.ensure, r.starts)
	if err == nil {
		return ep, nil
	}
	if !errors.Is(err, hosts.ErrStartFailed) && !errors.Is(err, hosts.ErrStartTimeout) {
		return api.Endpoint{}, err
	}
	_, _ = fmt.Fprintf(r.out, "%v\n\nLast lines of %s:\n%s\n\n", err, r.logPath, startLogTail(r.logPath))
	if r.confirm("Continue without a host, in this window only?") {
		return api.Endpoint{}, errStandalone
	}
	return api.Endpoint{}, err
}

// ensureRetrying ensures the host, starting it again after a crash on
// start until starts are failing.
func ensureRetrying(ctx context.Context, ensure func(context.Context) (api.Endpoint, error), starts *hostStarts) (api.Endpoint, error) {
	for {
		ep, err := ensure(ctx)
		if !errors.Is(err, hosts.ErrStartFailed) || starts.failing() {
			return ep, err
		}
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

// hostLocator finds the host again for an attached client whose stream
// ended.
type hostLocator struct {
	runDir  string
	key     string
	socket  string
	logPath string
	ensure  func(ctx context.Context) (api.Endpoint, error)
	starts  *hostStarts
}

// locate returns the socket to reconnect to: the same one while the host
// lock is held, and otherwise a restarted host's, so the first client to
// notice a dead host restarts it. It stops restarting a host whose starts
// are failing until they age out.
func (l *hostLocator) locate(ctx context.Context) (string, error) {
	if hosts.Running(l.runDir, l.key) {
		return l.socket, nil
	}
	if l.starts.failing() {
		return "", fmt.Errorf("the Anvil host keeps stopping as it starts (log: %s)", l.logPath)
	}
	ep, err := ensureRetrying(ctx, l.ensure, l.starts)
	if err != nil {
		return "", err
	}
	l.socket = ep.Socket
	return ep.Socket, nil
}

// connectionNoticeTTL keeps news of a lost host on the status line until
// the next news replaces it.
const connectionNoticeTTL = 24 * time.Hour

// hostNotices wraps send so the stream's connection and update news
// reaches the status line.
func hostNotices(send func(tea.Msg)) func(tea.Msg) {
	var ready, failed util.InfoMsg
	return func(msg tea.Msg) {
		switch m := msg.(type) {
		case remote.HostConnection:
			switch m.State {
			case remote.HostLost:
				send(util.InfoMsg{Type: util.InfoTypeWarn, Msg: "Anvil is restarting", TTL: connectionNoticeTTL})
			case remote.HostReconnected:
				send(util.InfoMsg{Type: util.InfoTypeSuccess, Msg: "Reconnected"})
			case remote.HostUnreachable:
				send(util.InfoMsg{Type: util.InfoTypeError, Msg: "Can't reach the Anvil host: " + m.Err.Error(), TTL: connectionNoticeTTL})
			}
		case remote.HostUpdateFailed:
			if m.Failed == nil {
				send(util.ClearStatusMsg{Of: failed})
				return
			}
			failed = util.InfoMsg{Type: util.InfoTypeError, Msg: "Anvil update failed its check: " + m.Failed.Reason, TTL: connectionNoticeTTL}
			send(failed)
		case remote.HostRebuilt:
			send(ui.HostRebuiltMsg{})
		case remote.HostUpdateReady:
			if m.Ready == nil {
				send(util.ClearStatusMsg{Of: ready})
				return
			}
			ready = util.InfoMsg{Type: util.InfoTypeUpdate, Msg: updateReadyNotice(m.Ready), TTL: connectionNoticeTTL}
			send(ready)
		default:
			send(msg)
		}
	}
}

// updateReadyNotice says how to restart onto a ready update and which
// shell jobs that kills.
func updateReadyNotice(r *api.UpdateReady) string {
	text := "Anvil update ready; /reload-instance restarts it"
	if len(r.Jobs) == 0 {
		return text
	}
	var commands []string
	for _, j := range r.Jobs {
		commands = append(commands, j.Command)
	}
	noun := "jobs"
	if len(r.Jobs) == 1 {
		noun = "job"
	}
	return fmt.Sprintf("%s (kills %d %s: %s)", text, len(r.Jobs), noun, strings.Join(commands, ", "))
}
