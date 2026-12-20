package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/Broderick-Westrope/anvil/internal/ui/util"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

type clock struct{ t time.Time }

var errCrash = errors.New("exit status 2")

func (c *clock) now() time.Time { return c.t }

// quickStarts is a start record whose retries don't wait.
func quickStarts() *hostStarts {
	starts := newHostStarts((&clock{t: time.Unix(1_000_000, 0)}).now)
	starts.wait = func(context.Context, time.Duration) error { return nil }
	return starts
}

func TestThreeHostsDyingWithinAMinuteOfStartingInTenMinutesAreFailing(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		lives []time.Duration
		after time.Duration
		want  bool
	}{
		"three quick deaths":           {lives: []time.Duration{time.Second, time.Second, time.Second}, want: true},
		"two quick deaths":             {lives: []time.Duration{time.Second, time.Second}},
		"one lived a minute":           {lives: []time.Duration{time.Second, time.Minute, time.Second}},
		"one died just under a minute": {lives: []time.Duration{time.Second, time.Minute - time.Millisecond, time.Second}, want: true},
		"oldest aged out":              {lives: []time.Duration{time.Second, time.Second, time.Second}, after: 8 * time.Minute},
		"oldest just inside":           {lives: []time.Duration{time.Second, time.Second, time.Second}, after: 8*time.Minute - time.Millisecond, want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &clock{t: time.Unix(1_000_000, 0)}
			starts := newHostStarts(c.now)
			for _, life := range tc.lives {
				started := c.t
				c.t = started.Add(life)
				starts.exited(started, errCrash, true)
				c.t = started.Add(time.Minute)
			}
			c.t = c.t.Add(-time.Minute + tc.lives[len(tc.lives)-1] + tc.after)

			require.Equal(t, tc.want, starts.failing())
		})
	}
}

func TestAReadyHostThatStopsCleanlySoonAfterIsntAFailedStart(t *testing.T) {
	t.Parallel()
	c := &clock{t: time.Unix(1_000_000, 0)}
	starts := newHostStarts(c.now)

	for range maxFailedStarts {
		starts.exited(c.t, nil, true)
	}

	require.False(t, starts.failing(), "a ready host told to stop exits cleanly")
}

func TestAnExitBeforeReadyIsLeftToTheStartThatSawIt(t *testing.T) {
	t.Parallel()
	c := &clock{t: time.Unix(1_000_000, 0)}
	starts := newHostStarts(c.now)

	for range maxFailedStarts {
		starts.exited(c.t, errCrash, false)
	}

	require.False(t, starts.failing(), "Ensure reports it as ErrStartFailed, which the retry counts")
}

func TestEveryStartThatEndsBeforeReadyCountsAsFailed(t *testing.T) {
	t.Parallel()
	failed := fmt.Errorf("reach the Anvil host: %w", hosts.ErrStartFailed)
	starts := quickStarts()
	script := &scriptedEnsure{errs: []error{failed, failed, failed, failed, failed}, ep: api.Endpoint{Socket: "s.sock"}}

	_, err := ensureRetrying(t.Context(), script.ensure, starts)

	require.ErrorIs(t, err, hosts.ErrStartFailed)
	require.Equal(t, maxFailedStarts, script.calls, "a clean exit or a peer's host dying counts too")
}

func TestRetriesOfAFailedStartWaitBetweenTries(t *testing.T) {
	t.Parallel()
	failed := fmt.Errorf("reach the Anvil host: %w", hosts.ErrStartFailed)
	starts := quickStarts()
	var waits []time.Duration
	starts.wait = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	script := &scriptedEnsure{errs: []error{failed, failed}, ep: api.Endpoint{Socket: "s.sock"}}

	ep, err := ensureRetrying(t.Context(), script.ensure, starts)

	require.NoError(t, err)
	require.Equal(t, "s.sock", ep.Socket)
	require.Equal(t, []time.Duration{time.Second, time.Second}, waits)
}

func TestARetryStopsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	failed := fmt.Errorf("reach the Anvil host: %w", hosts.ErrStartFailed)
	starts := quickStarts()
	starts.wait = func(context.Context, time.Duration) error { return context.Canceled }
	script := &scriptedEnsure{errs: []error{failed}, ep: api.Endpoint{Socket: "s.sock"}}

	_, err := ensureRetrying(t.Context(), script.ensure, starts)

	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, script.calls)
}

func TestAStartLogTailIsItsLastTwentyLines(t *testing.T) {
	t.Parallel()
	var lines []string
	for i := range 25 {
		lines = append(lines, fmt.Sprintf("line %d", i+1))
	}
	tests := map[string]struct {
		content string
		want    string
	}{
		"long":                {content: strings.Join(lines, "\n") + "\n", want: strings.Join(lines[5:], "\n")},
		"short":               {content: "panic: boom\ngoroutine 1\n", want: "panic: boom\ngoroutine 1"},
		"no trailing newline": {content: "a\nb", want: "a\nb"},
		"empty":               {content: "", want: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "k.start.log")
			require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))

			require.Equal(t, tc.want, startLogTail(path))
		})
	}
}

func TestAMissingStartLogHasNoTail(t *testing.T) {
	t.Parallel()

	require.Empty(t, startLogTail(filepath.Join(t.TempDir(), "gone.start.log")))
}

type scriptedEnsure struct {
	errs  []error
	ep    api.Endpoint
	calls int
}

func (s *scriptedEnsure) ensure(context.Context) (api.Endpoint, error) {
	s.calls++
	if len(s.errs) == 0 {
		return s.ep, nil
	}
	err := s.errs[0]
	s.errs = s.errs[1:]
	return api.Endpoint{}, err
}

func TestAClientReachingItsHostAtStartup(t *testing.T) {
	t.Parallel()
	failed := fmt.Errorf("reach the Anvil host: %w", hosts.ErrStartFailed)
	timedOut := fmt.Errorf("reach the Anvil host: %w", hosts.ErrStartTimeout)
	refused := errors.New("a standalone chief holds the lease")
	tests := map[string]struct {
		errs      []error
		answer    bool
		want      string
		wantErr   error
		wantCalls int
		asked     bool
	}{
		"ready":                      {want: "s.sock", wantCalls: 1},
		"crashes twice then starts":  {errs: []error{failed, failed}, want: "s.sock", wantCalls: 3},
		"crashes thrice, declined":   {errs: []error{failed, failed, failed}, wantErr: hosts.ErrStartFailed, wantCalls: 3, asked: true},
		"crashes thrice, standalone": {errs: []error{failed, failed, failed}, answer: true, wantErr: errStandalone, wantCalls: 3, asked: true},
		"times out, declined":        {errs: []error{timedOut}, wantErr: hosts.ErrStartTimeout, wantCalls: 1, asked: true},
		"times out, standalone":      {errs: []error{timedOut}, answer: true, wantErr: errStandalone, wantCalls: 1, asked: true},
		"refused":                    {errs: []error{refused}, wantErr: refused, wantCalls: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logPath := filepath.Join(t.TempDir(), "k.start.log")
			require.NoError(t, os.WriteFile(logPath, []byte("panic: boom\n"), 0o600))
			starts := quickStarts()
			script := &scriptedEnsure{errs: tc.errs, ep: api.Endpoint{Socket: "s.sock"}}
			var out strings.Builder
			var questions []string

			ep, err := hostReach{
				ensure: script.ensure, starts: starts, logPath: logPath, out: &out,
				confirm: func(q string) bool { questions = append(questions, q); return tc.answer },
			}.reach(t.Context())

			require.Equal(t, tc.wantCalls, script.calls)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, ep.Socket)
			if !tc.asked {
				require.Empty(t, questions)
				require.Empty(t, out.String())
				return
			}
			require.Equal(t, []string{"Continue without a host, in this window only?"}, questions)
			require.Contains(t, out.String(), "Last lines of "+logPath+":\npanic: boom\n")
		})
	}
}

func TestAStandaloneOfferIsYesOnlyWhenTheUserSaysSo(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		input string
		want  bool
	}{
		"y":        {input: "y\n", want: true},
		"yes":      {input: "yes\n", want: true},
		"Y":        {input: " Y \n", want: true},
		"enter":    {input: "\n"},
		"n":        {input: "n\n"},
		"no input": {input: ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder

			got := promptConfirm(strings.NewReader(tc.input), &out)("Continue?")

			require.Equal(t, tc.want, got)
			require.Equal(t, "Continue? [y/N] ", out.String())
		})
	}
}

func TestALocatorReconnectsToTheSameSocketWhileTheHostLockIsHeld(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	release, err := hosts.Claim(runDir, "k")
	require.NoError(t, err)
	t.Cleanup(release.Release)
	starts := newHostStarts(time.Now)
	script := &scriptedEnsure{ep: api.Endpoint{Socket: "new.sock"}}
	l := &hostLocator{runDir: runDir, key: "k", socket: "old.sock", ensure: script.ensure, starts: starts}

	socket, err := l.locate(t.Context())

	require.NoError(t, err)
	require.Equal(t, "old.sock", socket)
	require.Zero(t, script.calls)
}

func TestALocatorRestartsAHostWhoseLockIsFree(t *testing.T) {
	t.Parallel()
	failed := fmt.Errorf("reach the Anvil host: %w", hosts.ErrStartFailed)
	refused := errors.New("a standalone chief holds the lease")
	tests := map[string]struct {
		errs      []error
		want      string
		wantErr   error
		wantCalls int
	}{
		"starts":                    {want: "new.sock", wantCalls: 1},
		"crashes twice then starts": {errs: []error{failed, failed}, want: "new.sock", wantCalls: 3},
		"crashes thrice":            {errs: []error{failed, failed, failed}, wantErr: hosts.ErrStartFailed, wantCalls: 3},
		"refused":                   {errs: []error{refused}, wantErr: refused, wantCalls: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			starts := quickStarts()
			script := &scriptedEnsure{errs: tc.errs, ep: api.Endpoint{Socket: "new.sock"}}
			l := &hostLocator{runDir: t.TempDir(), key: "k", socket: "old.sock", ensure: script.ensure, starts: starts}

			socket, err := l.locate(t.Context())

			require.Equal(t, tc.wantCalls, script.calls)
			require.Equal(t, tc.want, socket)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			again, err := l.locate(t.Context())
			require.NoError(t, err)
			require.Equal(t, "new.sock", again, "the restarted host's socket is the one to keep")
		})
	}
}

func TestALocatorStopsRestartingAHostWhoseStartsAreFailing(t *testing.T) {
	t.Parallel()
	c := &clock{t: time.Unix(1_000_000, 0)}
	starts := newHostStarts(c.now)
	for range maxFailedStarts {
		starts.exited(c.t, errCrash, true)
	}
	script := &scriptedEnsure{ep: api.Endpoint{Socket: "new.sock"}}
	l := &hostLocator{runDir: t.TempDir(), key: "k", socket: "old.sock", logPath: "/run/k.start.log", ensure: script.ensure, starts: starts}

	_, err := l.locate(t.Context())

	require.EqualError(t, err, "the Anvil host keeps stopping as it starts (log: /run/k.start.log)")
	require.Zero(t, script.calls)
	c.t = c.t.Add(failedStartWindow)
	socket, err := l.locate(t.Context())
	require.NoError(t, err)
	require.Equal(t, "new.sock", socket)
}

func TestHostConnectionNewsReachesTheStatusLine(t *testing.T) {
	t.Parallel()
	other := pubsub.Event[workspace.InstanceChanged]{}
	tests := map[string]struct {
		msg  tea.Msg
		want tea.Msg
	}{
		"lost": {
			msg:  remote.HostConnection{State: remote.HostLost},
			want: util.InfoMsg{Type: util.InfoTypeWarn, Msg: "Anvil is restarting", TTL: connectionNoticeTTL},
		},
		"reconnected": {
			msg:  remote.HostConnection{State: remote.HostReconnected},
			want: util.InfoMsg{Type: util.InfoTypeSuccess, Msg: "Reconnected"},
		},
		"unreachable": {
			msg:  remote.HostConnection{State: remote.HostUnreachable, Err: errors.New("boom")},
			want: util.InfoMsg{Type: util.InfoTypeError, Msg: "Can't reach the Anvil host: boom", TTL: connectionNoticeTTL},
		},
		"rebuilt":   {msg: remote.HostRebuilt{BuildID: "b2"}, want: ui.HostRebuiltMsg{}},
		"restarted": {msg: remote.HostRestarted{}, want: ui.HostRestartedMsg{}},
		"other":     {msg: other, want: other},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []tea.Msg

			hostNotices(func(m tea.Msg) { got = append(got, m) })(tc.msg)

			require.Equal(t, []tea.Msg{tc.want}, got)
		})
	}
}

func TestAConnectionNoticeStaysUntilTheNextOne(t *testing.T) {
	t.Parallel()

	require.Equal(t, 24*time.Hour, connectionNoticeTTL)
}

func TestAnUpdateReadyStaysOnTheStatusLine(t *testing.T) {
	t.Parallel()
	later := time.Now().Add(time.Hour)
	tests := map[string]struct {
		ready *api.UpdateReady
		want  string
	}{
		"idle": {
			ready: &api.UpdateReady{BuildID: "new"},
			want:  "Anvil update ready; restarting in a moment, /reload-instance restarts now",
		},
		"busy until later": {
			ready: &api.UpdateReady{BuildID: "new", RestartAt: later.UnixMilli()},
			want:  "Anvil update ready; restarting by itself at " + later.Local().Format("15:04") + ", /reload-instance restarts now",
		},
		"busy past its time": {
			ready: &api.UpdateReady{BuildID: "new", RestartAt: time.Now().Add(-time.Minute).UnixMilli()},
			want:  "Anvil update ready; restarting in a moment, /reload-instance restarts now",
		},
		"jobs": {
			ready: &api.UpdateReady{BuildID: "new", RestartAt: later.UnixMilli(), Jobs: []api.Job{{ID: "J1", Command: "npm run dev"}, {ID: "J2", Command: "go test ./..."}}},
			want:  "Anvil update ready; restarts by itself once 2 jobs finish (npm run dev, go test ./...), /reload-instance restarts now and kills them",
		},
		"one job": {
			ready: &api.UpdateReady{BuildID: "new", Jobs: []api.Job{{ID: "J1", Command: "npm run dev"}}},
			want:  "Anvil update ready; restarts by itself once 1 job finishes (npm run dev), /reload-instance restarts now and kills them",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got []tea.Msg

			hostNotices(func(m tea.Msg) { got = append(got, m) })(remote.HostUpdateReady{Ready: tc.ready})

			require.Equal(t, []tea.Msg{util.InfoMsg{Type: util.InfoTypeUpdate, Msg: tc.want, TTL: connectionNoticeTTL}}, got)
		})
	}
}

func TestAnUpdateDueNowIsRestartingInAMoment(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	got := updateReadyNotice(&api.UpdateReady{BuildID: "new", RestartAt: now.UnixMilli()}, now)

	require.Equal(t, "Anvil update ready; restarting in a moment, /reload-instance restarts now", got)
}

func TestAWithdrawnUpdateReadyLeavesTheStatusLine(t *testing.T) {
	t.Parallel()
	var got []tea.Msg
	notices := hostNotices(func(m tea.Msg) { got = append(got, m) })
	notices(remote.HostUpdateReady{Ready: &api.UpdateReady{BuildID: "new"}})

	notices(remote.HostUpdateReady{})

	shown := util.InfoMsg{Type: util.InfoTypeUpdate, Msg: "Anvil update ready; restarting in a moment, /reload-instance restarts now", TTL: connectionNoticeTTL}
	require.Equal(t, []tea.Msg{shown, util.ClearStatusMsg{Of: shown}}, got)
}

func TestAFailedUpdateShowsOnTheStatusLineUntilWithdrawn(t *testing.T) {
	t.Parallel()
	var got []tea.Msg
	notices := hostNotices(func(m tea.Msg) { got = append(got, m) })

	notices(remote.HostUpdateFailed{Failed: &api.UpdateFailed{BuildID: "bad", Reason: "exit status 1: broken config"}})
	notices(remote.HostUpdateFailed{})

	shown := util.InfoMsg{Type: util.InfoTypeError, Msg: "Anvil update failed its check: exit status 1: broken config", TTL: connectionNoticeTTL}
	require.Equal(t, []tea.Msg{shown, util.ClearStatusMsg{Of: shown}}, got)
}

func TestAClientSaysWhenItWaitsForItsHostToRestart(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		state api.HostState
		want  string
	}{
		"restarting": {state: api.HostRestarting, want: "Waiting for the Anvil host to restart…\n"},
		"stopping":   {state: api.HostStopping, want: "Waiting for the Anvil host to restart…\n"},
		"ready":      {state: api.HostReady},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runDir := t.TempDir()
			held, err := hosts.Claim(runDir, "k")
			require.NoError(t, err)
			t.Cleanup(held.Release)
			require.NoError(t, hosts.WriteEndpoint(runDir, api.Endpoint{Key: "k", State: tc.state}))
			c := &cobra.Command{}
			c.SetContext(t.Context())
			var stderr strings.Builder
			c.SetErr(&stderr)
			ready := func(context.Context) (api.Endpoint, error) { return api.Endpoint{Socket: "s.sock"}, nil }

			_, _, err = supervisedHost(c, runDir, "k", ready, ready, newHostStarts(time.Now))

			require.NoError(t, err)
			require.Equal(t, tc.want, stderr.String())
		})
	}
}
