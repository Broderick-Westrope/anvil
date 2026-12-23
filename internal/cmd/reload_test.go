package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	ui "github.com/Broderick-Westrope/anvil/internal/ui/model"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/stretchr/testify/require"
)

// reloadRecorder records the order of the steps finishReload takes.
type reloadRecorder struct {
	out    bytes.Buffer
	steps  []string
	execed struct {
		exe  string
		args []string
		env  []string
	}
	execErr error
}

func (r *reloadRecorder) Close(clean bool) error {
	r.steps = append(r.steps, "close:"+map[bool]string{true: "clean", false: "dirty"}[clean])
	return nil
}

func (r *reloadRecorder) deps() reloadDeps {
	return reloadDeps{
		out:     &r.out,
		tracker: r,
		cleanup: sync.OnceFunc(func() { r.steps = append(r.steps, "cleanup") }),
		exec: func(exe string, args, env []string) error {
			r.steps = append(r.steps, "exec")
			if !strings.Contains(r.out.String(), "resume with:") {
				return errors.New("resume line not printed before exec")
			}
			r.execed.exe, r.execed.args, r.execed.env = exe, args, env
			return r.execErr
		},
		workDir: "/work",
		dataDir: "/data dir",
		debug:   true,
		now:     func() time.Time { return testHintTime },
	}
}

// testHintTime is a fixed clock for the timestamped resume hints.
var testHintTime = time.Date(2026, 10, 4, 15, 29, 33, 0, time.UTC)

func testReloadRequest() *ui.ReloadRequest {
	return &ui.ReloadRequest{
		Exe:         "/opt/my anvil/anvil",
		SessionID:   "sess-1",
		HandoffPath: "/state/reload/handoff-1.json",
		Yolo:        config.YoloFull,
	}
}

func TestFinishReloadOrder(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()

	require.NoError(t, finishReload(testReloadRequest(), deps))
	deps.cleanup()

	require.Equal(t, []string{"close:clean", "cleanup", "exec"}, r.steps)
	require.Equal(t, "/opt/my anvil/anvil", r.execed.exe)
	require.Equal(t, []string{"--session", "sess-1", "--there", "--data-dir", "/data dir", "--debug", "--yolo=full"}, r.execed.args)
	require.Equal(t,
		"[2026-10-04 15:29:33 UTC] Reloading anvil… if it doesn't come back, resume with:\n"+
			"  ANVIL_RELOAD_HANDOFF=/state/reload/handoff-1.json '/opt/my anvil/anvil' --session sess-1 --there --data-dir '/data dir' --debug --yolo=full\n\n",
		r.out.String())
}

func TestFinishReloadPassesChief(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.chief = true
	require.NoError(t, finishReload(testReloadRequest(), deps))

	require.Equal(t, []string{"--chief", "--data-dir", "/data dir", "--debug", "--yolo=full"}, r.execed.args)
}

func TestFinishReloadReleasesTheChiefLeaseBeforeExec(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.chief = true
	deps.releaseChief = func() { r.steps = append(r.steps, "release chief") }

	require.NoError(t, finishReload(testReloadRequest(), deps))

	require.Equal(t, []string{"close:clean", "cleanup", "release chief", "exec"}, r.steps,
		"the new process takes the lease before the old one exits on Windows")
}

func TestFinishReloadEnv(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	require.NoError(t, finishReload(testReloadRequest(), r.deps()))

	want := append(reload.ReplacementEnv(), reload.EnvHandoff+"=/state/reload/handoff-1.json")
	require.Equal(t, want, r.execed.env)
	var handoffVars int
	for _, kv := range r.execed.env {
		if strings.HasPrefix(kv, reload.EnvHandoff+"=") {
			handoffVars++
		}
	}
	require.Equal(t, 1, handoffVars)
}

func TestFinishReloadExecFailure(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{execErr: errors.New("exec format error")}

	err := finishReload(testReloadRequest(), r.deps())
	require.ErrorIs(t, err, r.execErr)
	require.Contains(t, r.out.String(), "resume with:\n  ANVIL_RELOAD_HANDOFF=")
	require.True(t, strings.HasSuffix(r.out.String(), "Reload failed: exec format error\n"))
}

func TestFinishReloadNilTracker(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.tracker = nil

	require.NotPanics(t, func() {
		require.NoError(t, finishReload(testReloadRequest(), deps))
	})
	require.Equal(t, []string{"cleanup", "exec"}, r.steps)
}

type handoffPermsStub struct {
	configured bool
	set        []permission.BouncerMode
}

func (s *handoffPermsStub) PermissionBouncerConfigured() bool { return s.configured }

func (s *handoffPermsStub) PermissionSetBouncerMode(mode permission.BouncerMode) {
	s.set = append(s.set, mode)
}

type handoffReceiverStub struct {
	calls  int
	draft  string
	parked map[string][]reload.ParkedItem
	notice string
	ack    func()
}

func (s *handoffReceiverStub) SetReloadHandoff(draft string, parked map[string][]reload.ParkedItem, notice string, ack func()) {
	s.calls++
	s.draft, s.parked, s.notice, s.ack = draft, parked, notice, ack
}

func writeTestHandoff(t *testing.T, h reload.Handoff) (string, string) {
	t.Helper()
	dir := reload.Dir(t.TempDir())
	path, err := reload.Write(dir, h)
	require.NoError(t, err)
	return dir, path
}

func TestApplyStartupHandoff(t *testing.T) {
	t.Parallel()
	dir, path := writeTestHandoff(t, reload.Handoff{
		SessionID: "sess-1", Draft: "unsent", BouncerMode: "shadow", FromVersion: "v1",
		Parked: map[string][]reload.ParkedItem{"sess-1": {{Text: "later"}}},
	})
	perms := &handoffPermsStub{configured: true}
	model := &handoffReceiverStub{}

	applyStartupHandoff(dir, path, "sess-1", perms, model, nil)

	require.Equal(t, []permission.BouncerMode{permission.BouncerShadow}, perms.set)
	require.Equal(t, 1, model.calls)
	require.Equal(t, "unsent", model.draft)
	require.Equal(t, map[string][]reload.ParkedItem{"sess-1": {{Text: "later"}}}, model.parked, "a standalone window keeps them parked")
	require.Equal(t, "Reloaded v1 → "+version.Version, model.notice)
	require.FileExists(t, path)
	model.ack()
	require.NoFileExists(t, path)
}

func TestReloadNotice(t *testing.T) {
	t.Parallel()
	require.Equal(t, "Reloaded v1 → v2", reloadNotice("v1", "v2"))
	require.Equal(t, "Reloaded v2 (same version)", reloadNotice("v2", "v2"))
}

func TestApplyStartupHandoffOtherSession(t *testing.T) {
	t.Parallel()
	dir, path := writeTestHandoff(t, reload.Handoff{SessionID: "sess-1", Draft: "unsent", BouncerMode: "shadow"})
	perms := &handoffPermsStub{configured: true}
	model := &handoffReceiverStub{}

	applyStartupHandoff(dir, path, "sess-2", perms, model, nil)

	require.Empty(t, perms.set)
	require.Zero(t, model.calls)
	require.FileExists(t, path)
}

func TestApplyStartupHandoffBouncerNotConfigured(t *testing.T) {
	t.Parallel()
	dir, path := writeTestHandoff(t, reload.Handoff{SessionID: "sess-1", BouncerMode: "enforce"})
	perms := &handoffPermsStub{}
	model := &handoffReceiverStub{}

	applyStartupHandoff(dir, path, "sess-1", perms, model, nil)

	require.Empty(t, perms.set)
	require.Equal(t, 1, model.calls)
}

func TestAnAttachedWindowsOwnHandoffKeepsItsParkedItemsParked(t *testing.T) {
	t.Parallel()
	parked := map[string][]reload.ParkedItem{"sess-1": {{Text: "later"}}}
	dir, path := writeTestHandoff(t, reload.Handoff{SessionID: "sess-1", Attached: true, Parked: parked})
	model := &handoffReceiverStub{}
	submit := func(map[string][]reload.ParkedItem) map[string][]reload.ParkedItem {
		t.Error("an attached window's parked items went to the host")
		return nil
	}

	applyStartupHandoff(dir, path, "sess-1", &handoffPermsStub{}, model, submit)

	require.Equal(t, parked, model.parked)
}

func TestApplyStartupHandoffInvalid(t *testing.T) {
	t.Parallel()
	dir := reload.Dir(t.TempDir())
	require.NoError(t, os.MkdirAll(dir, 0o700))
	model := &handoffReceiverStub{}

	applyStartupHandoff(dir, "/elsewhere/handoff.json", "sess-1", &handoffPermsStub{}, model, nil)
	applyStartupHandoff(dir, "", "sess-1", &handoffPermsStub{}, model, nil)

	require.Zero(t, model.calls)
}

// TestExecResumeUsesReplacementEnv mutates the package-level execAnvil, so it
// can't run in parallel.
func TestExecResumeUsesReplacementEnv(t *testing.T) {
	t.Setenv(reload.EnvHandoff, "/tmp/should-not-pass")
	orig := execAnvil
	t.Cleanup(func() { execAnvil = orig })

	var gotExe string
	var gotArgs, gotEnv []string
	execAnvil = func(exe string, args, env []string) error {
		gotExe, gotArgs, gotEnv = exe, args, env
		return nil
	}

	require.NoError(t, execResume("sess-9"))

	exe, err := os.Executable()
	require.NoError(t, err)
	require.Equal(t, exe, gotExe)
	require.Equal(t, []string{"--session", "sess-9", "--there"}, gotArgs)
	require.Equal(t, reload.ReplacementEnv(), gotEnv)
	for _, kv := range gotEnv {
		require.False(t, strings.HasPrefix(kv, reload.EnvHandoff+"="))
	}
}

func TestFinishReloadPassesItsInstanceAndTheChiefLeaseOnlyAfterShuttingDown(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.chief = true
	deps.instanceID = "feedbeef"
	deps.models = chosenLarge
	deps.keepInstance = func() { r.steps = append(r.steps, "keep instance") }
	deps.passChief = func() (uintptr, error) {
		r.steps = append(r.steps, "pass chief")
		return 9, nil
	}
	deps.releaseChief = func() { r.steps = append(r.steps, "release chief") }

	require.NoError(t, finishReload(testReloadRequest(), deps))

	require.Equal(t, []string{"close:clean", "keep instance", "cleanup", "pass chief", "exec"}, r.steps, "a passed lease is never released")
	require.Subset(t, r.execed.env, reload.PassEnv(reload.Passed{InstanceID: "feedbeef", LockFD: 9, Models: chosenLarge}))
}

func TestFinishReloadPassesTheChiefLeaseWithoutAnInstance(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.chief = true
	deps.passChief = func() (uintptr, error) { return 9, nil }

	require.NoError(t, finishReload(testReloadRequest(), deps))

	require.Contains(t, r.execed.env, reload.EnvLockFD+"=9")
}

func TestFinishReloadReleasesAChiefLeaseItCantPass(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.chief = true
	deps.instanceID = "feedbeef"
	deps.passChief = func() (uintptr, error) { return 0, fmt.Errorf("pass lock: %w", errors.ErrUnsupported) }
	deps.releaseChief = func() { r.steps = append(r.steps, "release chief") }

	require.NoError(t, finishReload(testReloadRequest(), deps))

	require.Equal(t, []string{"close:clean", "cleanup", "release chief", "exec"}, r.steps)
	require.Subset(t, r.execed.env, reload.PassEnv(reload.Passed{InstanceID: "feedbeef"}))
}

func TestFinishReloadStopsWhenTheChiefLeaseFailsToPass(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.chief = true
	deps.passChief = func() (uintptr, error) { return 0, errors.New("bad descriptor") }

	require.ErrorContains(t, finishReload(testReloadRequest(), deps), "bad descriptor")
	require.NotContains(t, r.steps, "exec")
}

func TestFinishReloadKeepsAStandaloneWindowStandaloneWhereHostsAreOn(t *testing.T) {
	t.Parallel()
	r := &reloadRecorder{}
	deps := r.deps()
	deps.stayStandalone = true

	require.NoError(t, finishReload(testReloadRequest(), deps))

	require.Equal(t, []string{"--session", "sess-1", "--there", "--data-dir", "/data dir", "--debug", "--yolo=full", "--standalone"}, r.execed.args,
		"the drained turns are this instance's, which only a standalone process resumes")
}
