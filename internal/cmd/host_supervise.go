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

const (
	quickDeath        = time.Minute
	failedStartWindow = 10 * time.Minute
	maxFailedStarts   = 3
)

type hostStarts struct {
	now func() time.Time

	mu     sync.Mutex
	failed []time.Time
}

func newHostStarts(now func() time.Time) *hostStarts {
	return &hostStarts{now: now}
}

// exited records a host's exit, err being its exit status. A host that
// exits cleanly was told to stop, so only a failed exit counts.
func (s *hostStarts) exited(startedAt time.Time, err error) {
	now := s.now()
	if err == nil || now.Sub(startedAt) >= quickDeath {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = append(s.failed, now)
}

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

const startLogTailLines = 20

func startLogTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-startLogTailLines):], "\n")
}

var errStandalone = errors.New("continue standalone")

type hostReach struct {
	ensure  func(ctx context.Context) (api.Endpoint, error)
	starts  *hostStarts
	logPath string
	out     io.Writer
	confirm func(question string) bool
}

func (r hostReach) reach(ctx context.Context) (api.Endpoint, error) {
	ep, err := ensureRetrying(ctx, r.ensure, r.starts)
	if err == nil {
		return ep, nil
	}
	if errors.Is(err, hosts.ErrNoHost) {
		_, _ = fmt.Fprintln(r.out, "No Anvil host runs here, and only a terminal outside Anvil starts one; running standalone.")
		return api.Endpoint{}, errStandalone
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

func ensureRetrying(ctx context.Context, ensure func(context.Context) (api.Endpoint, error), starts *hostStarts) (api.Endpoint, error) {
	for {
		ep, err := ensure(ctx)
		if !errors.Is(err, hosts.ErrStartFailed) || starts.failing() {
			return ep, err
		}
	}
}

func promptConfirm(in io.Reader, out io.Writer) func(question string) bool {
	return func(question string) bool {
		_, _ = fmt.Fprintf(out, "%s [y/N] ", question)
		answer, _ := bufio.NewReader(in).ReadString('\n')
		answer = strings.ToLower(strings.TrimSpace(answer))
		return answer == "y" || answer == "yes"
	}
}

type hostLocator struct {
	runDir  string
	key     string
	socket  string
	logPath string
	ensure  func(ctx context.Context) (api.Endpoint, error)
	starts  *hostStarts
}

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

const connectionNoticeTTL = 24 * time.Hour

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
		case remote.HostRestarted:
			send(ui.HostRestartedMsg{})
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
