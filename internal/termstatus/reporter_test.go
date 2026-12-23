package termstatus

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDebounceDelay(t *testing.T) {
	t.Parallel()
	require.Equal(t, 150*time.Millisecond, debounceDelay, "long enough to fold a short run's flicker, short enough to feel live")
}

type sink struct {
	mu     sync.Mutex
	writes []string
}

func (s *sink) send(write string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, write)
}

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

func statuses(reports []report) []string {
	var states []string
	for _, r := range reports {
		if r.osc == "7501" {
			states = append(states, r.pairs["state"])
		}
	}
	return states
}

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

func TestReporterSwitchingAwayFromARunShowsIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusWorking, SessionID: "s1"})
		synctest.Wait()
		r.Update(State{Status: StatusIdle, SessionID: "s2"})
		settle()

		require.Equal(t, []string{"working", "idle"}, statuses(out.reports(t)))
	})
}

func TestReporterFirstRunOfANewSessionShowsDone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle})
		synctest.Wait()
		r.Update(State{Status: StatusWorking, SessionID: "s1"})
		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		settle()

		require.Equal(t, []string{"idle", "done"}, statuses(out.reports(t)))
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

func TestReporterClearsResumeForASessionIDItCantSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{Token: specToken})
		defer r.Close(&bytes.Buffer{}, false)

		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		synctest.Wait()
		r.Update(State{Status: StatusIdle, SessionID: "s1\nrm"})
		settle()

		require.Equal(t, []string{"anvil --session s1 --there", "clear"}, resumes(out.reports(t)))
	})
}

func TestReporterSignsResumeReportsWithItsToken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, out := startTest(Config{Token: specToken})
		r.Update(State{Status: StatusIdle, SessionID: "s1"})
		synctest.Wait()
		var closed bytes.Buffer
		r.Close(&closed, true)

		out.mu.Lock()
		defer out.mu.Unlock()
		require.Len(t, out.writes, 1)
		require.True(t, strings.HasSuffix(out.writes[0], resumeReport(specToken, 4242, time.Now(), []string{"anvil", "--session", "s1", "--there"})))
		require.True(t, strings.HasSuffix(closed.String(), resumeReport(specToken, 4242, time.Now(), nil)))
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
