package termstatus

import (
	"bytes"
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// The example token and reports in the Program Resume spec
// (https://www.superlogical.com/rex/docs/build/program-resume#examples).
const specToken = "dummy-token-replace-me"

var specTime = time.Unix(1795543200, 0)

func TestResumeReportMatchesTheSpecExamples(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		argv []string
		want string
	}{
		"register": {
			argv: []string{"nvim", "-S", "/home/user/.local/state/nvim/sessions/8f2c1d.vim"},
			want: "\x1b]7577;pid=74877:time=1795543200:argv=bnZpbQ==,LVM=,L2hvbWUvdXNlci8ubG9jYWwvc3RhdGUvbnZpbS9zZXNzaW9ucy84ZjJjMWQudmlt:mac=9dbb99bfb856749a87563839d7ce9062818d78cf25909db93f309e0cd3b1909b\x1b\\",
		},
		"clear": {
			want: "\x1b]7577;pid=74877:time=1795543200:clear=1:mac=c30603369f98fef581a4098be889175b0c74f0641e49f8b25f4326cb38f97c93\x1b\\",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, resumeReport(specToken, 74877, specTime, tc.argv))
		})
	}
}

// report is one decoded OSC 7501 or 7577 report.
type report struct {
	osc   string
	pairs map[string]string
}

// decode splits a write into its reports and decodes the base64 values the
// tests read.
func decode(t *testing.T, write string) []report {
	t.Helper()
	var reports []report
	for _, seq := range strings.Split(write, "\x1b\\") {
		if seq == "" {
			continue
		}
		body, ok := strings.CutPrefix(seq, "\x1b]")
		require.True(t, ok, "report %q starts with OSC", seq)
		osc, rest, _ := strings.Cut(body, ";")
		r := report{osc: osc, pairs: map[string]string{}}
		for _, pair := range strings.Split(rest, ":") {
			key, value, _ := strings.Cut(pair, "=")
			if key == "msg" || key == "title" {
				decoded, err := base64.StdEncoding.DecodeString(value)
				require.NoError(t, err)
				value = string(decoded)
			}
			if key == "argv" {
				var args []string
				for _, elem := range strings.Split(value, ",") {
					decoded, err := base64.StdEncoding.DecodeString(elem)
					require.NoError(t, err)
					args = append(args, string(decoded))
				}
				value = strings.Join(args, " ")
			}
			r.pairs[key] = value
		}
		reports = append(reports, r)
	}
	return reports
}

func TestStatusReport(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 100) // 200 bytes, over the 192-byte cap.
	tests := map[string]struct {
		state State
		want  map[string]string
	}{
		"working with a title": {
			state: State{Status: StatusWorking, SessionTitle: "Fix the \x1b[1mferry\x1b[0m\nrouting", Message: "ignored"},
			want:  map[string]string{"state": "working", "app": "anvil", "title": "Fix the ferry routing"},
		},
		"blocked on a permission": {
			state: State{Status: StatusBlocked, Message: "Permission required: bash"},
			want:  map[string]string{"state": "blocked", "app": "anvil", "kind": "permission", "msg": "Permission required: bash"},
		},
		"long title cut between runes": {
			state: State{Status: StatusIdle, SessionTitle: long},
			want:  map[string]string{"state": "idle", "app": "anvil", "title": strings.Repeat("é", 96)},
		},
		"long title cut inside a rune drops it": {
			state: State{Status: StatusIdle, SessionTitle: "a" + long},
			want:  map[string]string{"state": "idle", "app": "anvil", "title": "a" + strings.Repeat("é", 95)},
		},
		"title exactly at the cap": {
			state: State{Status: StatusIdle, SessionTitle: strings.Repeat("ab", 96)},
			want:  map[string]string{"state": "idle", "app": "anvil", "title": strings.Repeat("ab", 96)},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reports := decode(t, statusReport(tc.state))
			require.Len(t, reports, 1)
			require.Equal(t, "7501", reports[0].osc)
			require.Equal(t, tc.want, reports[0].pairs)
		})
	}
}

func TestEnabled(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		env  []string
		want bool
	}{
		"plain terminal": {env: []string{"TERM=xterm-256color"}, want: true},
		"herdr pane":     {env: []string{"HERDR_ENV=1"}, want: false},
		"last one wins":  {env: []string{"HERDR_ENV=1", "HERDR_ENV=0"}, want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, Enabled(tc.env))
		})
	}
}

func TestDebounceDelay(t *testing.T) {
	t.Parallel()
	require.Equal(t, 150*time.Millisecond, debounceDelay, "long enough to fold a short run's flicker, short enough to feel live")
}

// sink collects what a Reporter sends.
type sink struct {
	mu     sync.Mutex
	writes []string
}

func (s *sink) send(write string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, write)
}

// reports returns every report sent so far, decoded, and forgets them.
func (s *sink) reports(t *testing.T) []report {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []report
	for _, write := range s.writes {
		all = append(all, decode(t, write)...)
	}
	s.writes = nil
	return all
}

// statuses returns the state of each OSC 7501 report in reports.
func statuses(reports []report) []string {
	var states []string
	for _, r := range reports {
		if r.osc == "7501" {
			states = append(states, r.pairs["state"])
		}
	}
	return states
}

// resumes returns the command, or "clear", of each OSC 7577 report.
func resumes(reports []report) []string {
	var cmds []string
	for _, r := range reports {
		if r.osc != "7577" {
			continue
		}
		if r.pairs["clear"] == "1" {
			cmds = append(cmds, "clear")
			continue
		}
		cmds = append(cmds, r.pairs["argv"])
	}
	return cmds
}

const testDebounce = 50 * time.Millisecond

func startTest(cfg Config) (*Reporter, *sink) {
	out := &sink{}
	r := newReporter(cfg, time.Now, 4242, testDebounce)
	r.Start(out.send)
	return r, out
}

// settle lets the debounce fire and the loop go idle.
func settle() {
	time.Sleep(testDebounce * 2)
	synctest.Wait()
}

func TestReporterFirstUpdateIsImmediate(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle})
		synctest.Wait()

		require.Equal(t, []string{"idle"}, statuses(out.reports(t)))
	})
}

func TestReporterDoneAfterARun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		synctest.Wait()
		r.Update(State{Status: StatusWorking, SessionID: "s1"})
		settle()
		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		settle()
		require.Equal(t, []string{"idle", "working", "done"}, statuses(out.reports(t)))

		r.Update(State{Status: StatusIdle, SessionID: "s1", SessionTitle: "Ferry timetable"})
		settle()
		require.Equal(t, []string{"done"}, statuses(out.reports(t)), "a title arriving after the run keeps it done")

		r.Update(State{Status: StatusIdle, SessionID: "s2"})
		settle()
		require.Equal(t, []string{"idle"}, statuses(out.reports(t)), "switching session means the user is here")
	})
}

func TestReporterShortRunStillShowsDone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle})
		synctest.Wait()
		r.Update(State{Status: StatusWorking})
		r.Update(State{Status: StatusIdle})
		settle()

		require.Equal(t, []string{"idle", "done"}, statuses(out.reports(t)))
	})
}

func TestReporterBlockedThenDone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusBlocked, Message: "Permission required: edit"})
		synctest.Wait()
		r.Update(State{Status: StatusIdle})
		settle()

		reports := out.reports(t)
		require.Equal(t, []string{"blocked", "done"}, statuses(reports))
		require.Equal(t, "Permission required: edit", reports[0].pairs["msg"])
	})
}

func TestReporterIdenticalUpdatesReportOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		for range 5 {
			r.Update(State{Status: StatusWorking})
		}
		settle()

		require.Equal(t, []string{"working"}, statuses(out.reports(t)))
	})
}

func TestReporterSendsNothingWhenASnapshotChangesBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle, SessionTitle: "Tidepool sync"})
		synctest.Wait()
		out.reports(t)
		r.Update(State{Status: StatusIdle, SessionTitle: "Tidepool"})
		r.Update(State{Status: StatusIdle, SessionTitle: "Tidepool sync"})
		settle()

		out.mu.Lock()
		defer out.mu.Unlock()
		require.Empty(t, out.writes)
	})
}

func TestReporterSendsTheLatestSnapshotOnceStarted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReporter(Config{}, time.Now, 4242, testDebounce)
		defer r.Close(&bytes.Buffer{}, false)
		r.Update(State{Status: StatusWorking})
		r.Update(State{Status: StatusBlocked, Message: "Permission required: bash"})

		out := &sink{}
		r.Start(out.send)
		synctest.Wait()

		require.Equal(t, []string{"blocked"}, statuses(out.reports(t)))
	})
}

func TestReporterClosedBeforeStartSendsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newReporter(Config{Token: specToken}, time.Now, 4242, testDebounce)
		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		var closed bytes.Buffer
		r.Close(&closed, true)

		out := &sink{}
		r.Start(out.send)
		synctest.Wait()

		require.Empty(t, closed.String())
		require.Empty(t, out.reports(t))
	})
}

func TestReporterResumeCommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{Token: specToken})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle})
		synctest.Wait()
		require.Empty(t, resumes(out.reports(t)), "nothing to reopen before a session exists")

		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		settle()
		reports := out.reports(t)
		require.Equal(t, []string{"anvil --session s1 --there"}, resumes(reports))
		require.Equal(t, "4242", reports[len(reports)-1].pairs["pid"])

		r.Update(State{Status: StatusWorking, SessionID: "s1"})
		settle()
		require.Empty(t, resumes(out.reports(t)), "an unchanged command isn't sent again")

		r.Update(State{Status: StatusIdle, SessionID: "s2"})
		settle()
		require.Equal(t, []string{"anvil --session s2 --there"}, resumes(out.reports(t)))

		r.Update(State{Status: StatusIdle})
		settle()
		require.Equal(t, []string{"clear"}, resumes(out.reports(t)), "a new, empty session shouldn't reopen the old one")
	})
}

func TestReporterChiefResumesWithChiefFlag(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{Chief: true, Token: specToken})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle})
		synctest.Wait()
		r.Update(State{Status: StatusIdle, SessionID: "chief-1"})
		settle()

		require.Equal(t, []string{"anvil --chief"}, resumes(out.reports(t)))
	})
}

func TestReporterWithoutTokenSendsNoResume(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{Chief: true})
		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		synctest.Wait()
		var closed bytes.Buffer
		r.Close(&closed, true)

		require.Empty(t, resumes(out.reports(t)))
		require.Empty(t, resumes(decode(t, closed.String())))
	})
}

func TestReporterClose(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		ended       bool
		wantStatus  []string
		wantResumes []string
	}{
		"user quit clears what the terminal holds": {ended: true, wantStatus: []string{"clear"}, wantResumes: []string{"clear"}},
		"killed with its terminal keeps it":        {ended: false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := startTest(Config{Token: specToken})
				r.Update(State{Status: StatusIdle, SessionID: "s1"})
				synctest.Wait()

				var closed bytes.Buffer
				r.Close(&closed, tc.ended)
				r.Close(&closed, tc.ended)

				reports := decode(t, closed.String())
				require.Equal(t, tc.wantStatus, statuses(reports))
				require.Equal(t, tc.wantResumes, resumes(reports))
			})
		})
	}
}

func TestReporterCloseBeforeAnyReportWritesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := startTest(Config{Token: specToken})
		var closed bytes.Buffer
		r.Close(&closed, true)
		require.Empty(t, closed.String())
	})
}

func TestNilReporterIsSafe(t *testing.T) {
	t.Parallel()
	var r *Reporter
	r.Update(State{Status: StatusWorking})
	r.Start(func(string) { t.Error("a nil Reporter sent a report") })
	r.Close(&bytes.Buffer{}, true)
}
