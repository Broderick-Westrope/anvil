package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/Broderick-Westrope/anvil/internal/herdr"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/termstatus"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/ui/common"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/stretchr/testify/require"
)

type closeRecorder struct {
	closed []bool
	err    error
}

func (r *closeRecorder) Close(clean bool) error {
	r.closed = append(r.closed, clean)
	return r.err
}

func testWindow(tracker recoveryCloser) *window {
	return &window{termination: &terminationWatch{signals: make(chan os.Signal, 1)}, tracker: tracker}
}

func TestAWindowExitsCleanlyOnlyWhenNothingEndedIt(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		cancelled  bool
		terminated bool
		want       bool
	}{
		"the user quit":     {want: true},
		"its context ended": {cancelled: true},
		"it was terminated": {terminated: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			tracker := &closeRecorder{}
			w := testWindow(tracker)
			if tc.terminated {
				w.termination.signals <- syscall.SIGTERM
			}

			got := w.exitedCleanly(ctx)
			w.close()

			require.Equal(t, tc.want, got)
			require.Equal(t, []bool{tc.want}, tracker.closed, "the recovery record is closed as the window exited")
		})
	}
}

func TestAWindowWithoutRecoveryCloses(t *testing.T) {
	t.Parallel()

	require.NotPanics(t, testWindow(nil).close)
}

// Not parallel: it captures the default logger.
func TestAWindowSaysWhenItCantCloseItsRecoveryRecord(t *testing.T) {
	tests := map[string]struct {
		err  error
		want bool
	}{
		"closed":          {},
		"failed to close": {err: errors.New("disk full"), want: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)

			testWindow(&closeRecorder{err: tc.err}).close()

			require.Equal(t, tc.want, strings.Contains(logs.String(), "Failed to close session recovery record"), logs.String())
		})
	}
}

func TestAWindowTracksItsSessionsForRecoveryWhenItCan(t *testing.T) {
	tests := map[string]struct {
		unwritable bool
		want       bool
	}{
		"a writable data directory":     {want: true},
		"a data directory it can't use": {unwritable: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := branchfixture.New(t)
			t.Setenv("HERDR_ENV", "")
			t.Setenv(herdr.EnvReporting, "")
			if tc.unwritable {
				file := filepath.Join(t.TempDir(), "file")
				require.NoError(t, os.WriteFile(file, nil, 0o600))
				t.Setenv("ANVIL_GLOBAL_DATA", file)
			}
			logs := captureLogs(t)

			model := ui.New(common.DefaultCommon(f.Workspace), "", false)
			w := openWindow(model, false)
			defer w.close()

			require.Equal(t, tc.want, w.tracker != nil)
			require.NotPanics(t, func() { model.Update(tea.WindowSizeMsg{Width: 80, Height: 24}) }, "outside herdr the window reports its state to the terminal")
			require.Equal(t, !tc.want, strings.Contains(logs.String(), "Failed to enable session recovery"), logs.String())
		})
	}
}

func TestAWindowReportsToItsTerminalOnlyOutsideHerdr(t *testing.T) {
	tests := map[string]struct {
		herdrEnv string
		want     bool
	}{
		"a plain terminal":                {want: true},
		"a herdr pane it can't report to": {herdrEnv: "1"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			f := branchfixture.New(t)
			t.Setenv("HERDR_ENV", tc.herdrEnv)
			t.Setenv("HERDR_PANE_ID", "")
			t.Setenv(herdr.EnvReporting, "")

			w := openWindow(ui.New(common.DefaultCommon(f.Workspace), "", false), false)
			defer w.close()

			require.Nil(t, w.herdr)
			require.Equal(t, tc.want, w.status != nil)
		})
	}
}

func TestAWindowPassesItsStateToTheTerminal(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		state herdr.State
		want  []string
	}{
		"idle":    {state: herdr.State{Status: herdr.StatusIdle, SessionTitle: "Ferry"}, want: []string{"state=idle", "title=" + base64.StdEncoding.EncodeToString([]byte("Ferry"))}},
		"working": {state: herdr.State{Status: herdr.StatusWorking}, want: []string{"state=working"}},
		"blocked": {
			state: herdr.State{Status: herdr.StatusBlocked, Message: "Permission required: bash"},
			want:  []string{"state=blocked", "msg=" + base64.StdEncoding.EncodeToString([]byte("Permission required: bash"))},
		},
		"a status the terminal doesn't know": {state: herdr.State{Status: "napping"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var sent []string
				w := &window{status: termstatus.New(termstatus.Config{})}
				w.status.Start(func(report string) { sent = append(sent, report) })
				defer w.status.Close(io.Discard, false)

				w.reportStatus(tc.state)
				synctest.Wait()

				if tc.want == nil {
					require.Empty(t, sent)
					return
				}
				require.Len(t, sent, 1)
				for _, want := range tc.want {
					require.Contains(t, sent[0], want)
				}
			})
		})
	}
}

type plainModel struct{}

func (plainModel) Init() tea.Cmd                       { return nil }
func (plainModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return plainModel{}, nil }
func (plainModel) View() tea.View                      { return tea.NewView("") }

func TestAWindowGathersHowItsTUIEnded(t *testing.T) {
	t.Parallel()
	crash := errors.New("render: broken pipe")
	tests := map[string]struct {
		err       error
		want      windowExit
		wantClose []bool
	}{
		"a crash":               {err: crash, want: windowExit{err: crash}, wantClose: []bool{false}},
		"a model it can't read": {want: windowExit{clean: true}, wantClose: []bool{true}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracker := &closeRecorder{}
			w := testWindow(tracker)

			got := w.exit(t.Context(), plainModel{}, tc.err)
			w.close()

			require.Equal(t, tc.want, got)
			require.Equal(t, tc.wantClose, tracker.closed, "a crash leaves the recovery record behind")
		})
	}
}

func TestAnEndedWindowReloadsCrashesOrSaysHowToResume(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 9, 30, 0, 0, time.UTC)
	req := &ui.ReloadRequest{Exe: "/bin/anvil", SessionID: "s1"}
	reloadFailed := errors.New("exec: no such file")
	tests := map[string]struct {
		exit       windowExit
		chief      bool
		wantErr    string
		wantReload bool
		wantOut    string
	}{
		"a crash": {
			exit:    windowExit{err: errors.New("render: broken pipe"), sessionID: "s1"},
			wantErr: "Anvil crashed",
		},
		"a reload after a clean exit": {
			exit:       windowExit{clean: true, reload: req, sessionID: "s1"},
			wantErr:    reloadFailed.Error(),
			wantReload: true,
		},
		"a reload asked for before the window was ended": {
			exit:    windowExit{reload: req, sessionID: "s1", sessionTitle: "Fix login"},
			wantOut: hintTimestamp(now) + "Resume \"Fix login\" with:\n  " + session.ResumeCommand("s1") + "\n",
		},
		"the chief quit": {
			exit:    windowExit{clean: true, sessionID: "s1"},
			chief:   true,
			wantOut: hintTimestamp(now) + "Resume this session with:\n  " + session.ChiefResumeCommand + "\n",
		},
		"no session open": {exit: windowExit{clean: true}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			var reloaded *ui.ReloadRequest

			err := finishWindow(&out, tc.exit, tc.chief, func(r *ui.ReloadRequest) error {
				reloaded = r
				return reloadFailed
			}, now)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.wantReload, reloaded == req)
			require.Equal(t, tc.wantOut, out.String())
		})
	}
}
