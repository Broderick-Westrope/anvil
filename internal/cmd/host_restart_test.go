package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/reload"
	"github.com/Broderick-Westrope/anvil/internal/version"
	"github.com/stretchr/testify/require"
)

type fakeRestartHost struct {
	builds     []string
	preflights int
	failFrom   int
	states     []api.HostState
	drained    bool
	resumed    bool
	cantHost   bool
	drainErr   error
	schemaErr  error
	resumeErr  error
	noInstance bool
	// exe is the binary the restart would exec, "/bin/anvil" by default,
	// and key the host's key, by default the key exe resolves to.
	exe string
	key string
}

func (f *fakeRestartHost) restart() *hostRestart {
	instanceID := "feedbeef"
	if f.noInstance {
		instanceID = ""
	}
	exe := f.exe
	if exe == "" {
		exe = "/bin/anvil"
	}
	key := f.key
	if key == "" {
		key = hosts.Key(hosts.ResolveExecutable(exe), "/data", "/repo")
	}
	return &hostRestart{
		ctx:        context.Background(),
		workDir:    "/repo",
		dataDir:    "/data",
		key:        key,
		instanceID: instanceID,
		executable: func() (string, error) { return exe, nil },
		buildID: func(string) (string, error) {
			id := f.builds[0]
			if len(f.builds) > 1 {
				f.builds = f.builds[1:]
			}
			return id, nil
		},
		preflight: func(context.Context, string, string, string) (string, error) {
			f.preflights++
			if f.failFrom > 0 && f.preflights >= f.failFrom {
				return "", errors.New("exit status 1: config is broken")
			}
			return "v2", nil
		},
		canHost: func(context.Context, string) error {
			if f.cantHost {
				return fmt.Errorf("%w: exit status 1: unknown command \"serve\"", reload.ErrCantHost)
			}
			return nil
		},
		schema:   func(context.Context) error { return f.schemaErr },
		drain:    func(context.Context) error { f.drained = true; return f.drainErr },
		resume:   func(context.Context) error { f.resumed = true; return f.resumeErr },
		setState: func(s api.HostState) { f.states = append(f.states, s) },
		ready:    make(chan restartTarget, 1),
	}
}

func waitReady(t *testing.T, r *hostRestart) string {
	t.Helper()
	select {
	case target := <-r.ready:
		return target.exe
	case <-time.After(5 * time.Second):
		t.Fatal("the restart never got ready to exec")
		return ""
	}
}

func TestAHostRestartDrainsThenExecsTheCheckedBinary(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()

	require.NoError(t, r.start(t.Context()))

	require.Equal(t, "/bin/anvil", waitReady(t, r))
	require.True(t, f.drained)
	require.Equal(t, []api.HostState{api.HostRestarting}, f.states)
	require.False(t, f.resumed)
	require.Equal(t, 1, f.preflights, "a binary unchanged by the drain isn't checked again")
}

func TestAHostRestartWhoseBinaryFailsPreflightChangesNothing(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}, failFrom: 1}
	r := f.restart()

	err := r.start(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonPreflightFailed, wire.Reason)
	require.Contains(t, wire.Message, "config is broken")
	require.False(t, f.drained)
	require.Empty(t, f.states)
	require.Empty(t, r.ready)
	f.failFrom = 0
	require.NoError(t, r.start(t.Context()), "a refused restart can be tried again")
}

func TestAHostRestartOnADatabaseThatCantKeepItsTurnsStopsNothing(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}, schemaErr: errors.New(`repair the schema with "ALTER TABLE resume_markers": no`)}
	r := f.restart()

	err := r.start(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonPreflightFailed, wire.Reason)
	require.Contains(t, wire.Message, "the database can't keep this host's turns")
	require.Contains(t, wire.Message, "resume_markers")
	require.False(t, f.drained, "no turn is stopped")
	require.Empty(t, f.states)
	require.Empty(t, r.ready)
}

func TestAHostRestartRechecksABinaryReplacedDuringTheDrain(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2", "b3"}}
	r := f.restart()

	require.NoError(t, r.start(t.Context()))

	select {
	case target := <-r.ready:
		require.Equal(t, "/bin/anvil", target.exe)
		require.Equal(t, "b3", target.buildID, "the exec checks the binary the recheck passed")
	case <-time.After(5 * time.Second):
		t.Fatal("the restart never got ready to exec")
	}
	require.Equal(t, 2, f.preflights)
}

func TestAHostRestartWhoseReplacedBinaryFailsResumesInPlace(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2", "b3"}, failFrom: 2}
	r := f.restart()

	require.NoError(t, r.start(t.Context()))

	require.Eventually(t, func() bool { return r.idle() }, 5*time.Second, time.Millisecond)
	require.True(t, f.resumed, "the host resumes its own markers and stays up")
	require.Equal(t, []api.HostState{api.HostRestarting, api.HostReady}, f.states)
	require.Empty(t, r.ready)
}

func TestAHostRestartWhoseDrainCantCarryEverythingResumesInPlace(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}, drainErr: errors.New("carry prompts: disk full")}
	r := f.restart()

	require.NoError(t, r.start(t.Context()))

	require.Eventually(t, func() bool { return r.idle() }, 5*time.Second, time.Millisecond)
	require.True(t, f.resumed, "what the drain couldn't carry stays in this host")
	require.Equal(t, []api.HostState{api.HostRestarting, api.HostReady}, f.states)
	require.Empty(t, r.ready)
}

func TestAHostRestartWhoseDrainFailsResumesInPlaceThoughTheBinaryChanged(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2", "b3"}, drainErr: errors.New("carry prompts: disk full")}
	r := f.restart()

	require.NoError(t, r.start(t.Context()))

	require.Eventually(t, func() bool { return r.idle() }, 5*time.Second, time.Millisecond)
	require.True(t, f.resumed)
	require.Empty(t, r.ready, "a failed drain isn't rescued by checking the new binary")
	require.Equal(t, 1, f.preflights)
}

// Not parallel: it captures the default logger.
func TestAHostRestartThatCantResumeInPlaceSaysSo(t *testing.T) {
	logs := captureLogs(t)
	f := &fakeRestartHost{builds: []string{"b2"}, drainErr: errors.New("carry prompts: disk full"), resumeErr: errors.New("queue: locked")}
	r := f.restart()

	require.NoError(t, r.start(t.Context()))

	require.Eventually(t, func() bool { return r.idle() }, 5*time.Second, time.Millisecond)
	require.Contains(t, logs.String(), "Failed to resume after an abandoned restart")
	require.Contains(t, logs.String(), "queue: locked")
	require.Equal(t, []api.HostState{api.HostRestarting, api.HostReady}, f.states, "the host stays up all the same")
}

func TestASecondHostRestartWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	require.NoError(t, r.start(t.Context()))

	err := r.start(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonRestarting, wire.Reason)
}

func TestAHostRestartPassesItsInstanceAndLockOnlyAfterShuttingDown(t *testing.T) {
	t.Parallel()
	var steps []string
	var gotExe string
	var gotArgs, gotEnv []string
	h := hostExec{
		buildID:    func(string) (string, error) { return "b2", nil },
		instanceID: "feedbeef",
		models:     chosenLarge,
		args:       []string{"serve", "--cwd", "/work"},
		keep:       func() { steps = append(steps, "keep instance") },
		closeServe: func() error { steps = append(steps, "stop serving"); return nil },
		shutdown:   func() { steps = append(steps, "shut down") },
		pass: func() (uintptr, error) {
			steps = append(steps, "pass lock")
			return 9, nil
		},
		exec: func(exe string, args, env []string) error {
			steps = append(steps, "exec")
			gotExe, gotArgs, gotEnv = exe, args, env
			return nil
		},
	}

	require.NoError(t, h.run(restartTarget{exe: "/bin/anvil", buildID: "b2"}))

	require.Equal(t, []string{"keep instance", "stop serving", "shut down", "pass lock", "exec"}, steps)
	require.Equal(t, "/bin/anvil", gotExe)
	require.Equal(t, []string{"serve", "--cwd", "/work"}, gotArgs)
	require.Subset(t, gotEnv, reload.PassEnv(reload.Passed{InstanceID: "feedbeef", LockFD: 9, Models: chosenLarge}), "the model chosen with ctrl+l lives only in memory, so it crosses the exec")
}

var chosenLarge = map[config.SelectedModelType]config.SelectedModel{
	config.SelectedModelTypeLarge: {Provider: "anthropic", Model: "claude-chosenLarge-4-5"},
}

// Not parallel: it captures the default logger.
func TestAHostRestartThatCantStopServingCleanlyStillExecs(t *testing.T) {
	logs := captureLogs(t)
	execed := false
	h := hostExec{
		buildID: func(string) (string, error) { return "b2", nil },
		keep:    func() {}, shutdown: func() {},
		closeServe: func() error { return errors.New("socket: busy") },
		pass:       func() (uintptr, error) { return 9, nil },
		exec:       func(string, []string, []string) error { execed = true; return nil },
	}

	require.NoError(t, h.run(restartTarget{exe: "/bin/anvil", buildID: "b2"}))

	require.True(t, execed)
	require.Contains(t, logs.String(), "Failed to stop serving cleanly for the restart")
	require.Contains(t, logs.String(), "socket: busy")
}

func TestAHostRestartThatCantPassItsLockDoesntExec(t *testing.T) {
	t.Parallel()
	h := hostExec{
		buildID: func(string) (string, error) { return "b2", nil },
		keep:    func() {}, closeServe: func() error { return nil }, shutdown: func() {},
		pass: func() (uintptr, error) { return 0, errors.New("bad descriptor") },
		exec: func(string, []string, []string) error {
			t.Fatal("exec'd without passing the lock")
			return nil
		},
	}

	require.ErrorContains(t, h.run(restartTarget{exe: "/bin/anvil", buildID: "b2"}), "bad descriptor")
}

func TestAHostRestartOntoABuildThatCantHostChangesNothing(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}, cantHost: true}
	r := f.restart()

	err := r.start(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonPreflightFailed, wire.Reason)
	require.Contains(t, wire.Message, `unknown command "serve"`)
	require.False(t, f.drained, "nothing drains for a binary that can't take the turns over")
	require.Empty(t, f.states)
}

func blockDrain(r *hostRestart) (draining <-chan struct{}, release func()) {
	entered := make(chan struct{})
	gate := make(chan struct{})
	drain := r.drain
	r.drain = func(ctx context.Context) error {
		close(entered)
		<-gate
		return drain(ctx)
	}
	return entered, func() { close(gate) }
}

func TestAStopDuringARestartDrainKeepsTheHostFromExecing(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	draining, release := blockDrain(r)
	require.NoError(t, r.start(t.Context()))
	<-draining

	r.stop()
	release()

	require.Never(t, func() bool { return len(r.ready) > 0 }, 100*time.Millisecond, 5*time.Millisecond)
	require.Eventually(t, r.idle, time.Second, time.Millisecond)
	require.False(t, f.resumed)
}

func TestAStopDuringAnAbandonedRestartLeavesTheHostStopping(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2", "b3"}, failFrom: 2}
	r := f.restart()
	draining, release := blockDrain(r)
	require.NoError(t, r.start(t.Context()))
	<-draining

	r.stop()
	release()

	require.Eventually(t, r.idle, time.Second, time.Millisecond)
	require.False(t, f.resumed, "the stop's own drain is the one that ends the host")
	require.Equal(t, []api.HostState{api.HostRestarting}, f.states, "nothing says ready in the middle of a stop")
}

func TestAStoppedHostRefusesARestart(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	r.stop()

	err := r.start(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.False(t, f.drained)
}

func TestAHostRestartWontExecABinaryReplacedDuringShutdown(t *testing.T) {
	t.Parallel()
	h := hostExec{
		buildID: func(string) (string, error) { return "b3", nil },
		keep:    func() {}, closeServe: func() error { return nil }, shutdown: func() {},
		pass: func() (uintptr, error) {
			t.Error("made the lock inheritable for a binary it won't exec")
			return 9, nil
		},
		exec: func(string, []string, []string) error {
			t.Fatal("exec'd a binary nothing checked")
			return nil
		},
	}

	err := h.run(restartTarget{exe: "/bin/anvil", buildID: "b2"})

	require.ErrorContains(t, err, "changed")
}

func TestAHostRestartHandsOverTheBuildItChecked(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	require.NoError(t, r.start(t.Context()))

	select {
	case target := <-r.ready:
		require.Equal(t, restartTarget{exe: "/bin/anvil", buildID: "b2"}, target)
	case <-time.After(5 * time.Second):
		t.Fatal("the restart never got ready to exec")
	}
}

func TestAHostRestartWithoutAnInstanceIDChangesNothing(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}, noInstance: true}
	r := f.restart()

	err := r.start(t.Context())

	var wire *api.Error
	require.ErrorAs(t, err, &wire)
	require.Equal(t, api.ReasonPreflightFailed, wire.Reason)
	require.False(t, f.drained, "a host whose jobs aren't persisted can't carry them across an exec")
	require.Empty(t, f.states)
}

func installedOver(t *testing.T) (exe, running string) {
	t.Helper()
	exe = filepath.Join(t.TempDir(), "anvil")
	require.NoError(t, os.WriteFile(exe, []byte("build one"), 0o755))
	running, err := version.FileBuildID(exe)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(exe, []byte("build two"), 0o755))
	return exe, running
}

func pollTwice(t *testing.T, run func(ctx context.Context, polls <-chan time.Time)) {
	t.Helper()
	polls := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		run(ctx, polls)
		close(done)
	}()
	start := time.Now()
	polls <- start
	polls <- start.Add(time.Minute)
	cancel()
	<-done
}

func TestAQuietHostRestartsOntoABuildInstalledOverItsExecutable(t *testing.T) {
	t.Parallel()
	exe, running := installedOver(t)
	f := &fakeRestartHost{builds: []string{"b2"}, exe: exe}
	r := f.restart()

	pollTwice(t, func(ctx context.Context, polls <-chan time.Time) {
		w := hostUpdateWatch(exe, running, r, idleUpdateDeps())
		w.Polls = polls
		w.Run(ctx)
	})

	require.Equal(t, exe, waitReady(t, r))
}

func TestAHostAlreadyRestartingOnlySaysTheUpdateIsReady(t *testing.T) {
	t.Parallel()
	exe, running := installedOver(t)
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	r.running.Store(true)
	var mu sync.Mutex
	var readies []string

	pollTwice(t, func(ctx context.Context, polls <-chan time.Time) {
		deps := idleUpdateDeps()
		deps.ready = func(id string, _ time.Time) {
			mu.Lock()
			defer mu.Unlock()
			readies = append(readies, id)
		}
		w := hostUpdateWatch(exe, running, r, deps)
		w.Polls = polls
		w.Run(ctx)
	})

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, readies, 1)
	require.Zero(t, f.preflights)
}

func idleUpdateDeps() hostUpdateDeps {
	return hostUpdateDeps{
		busy:      func() bool { return false },
		shells:    func() bool { return false },
		lastInput: func() time.Time { return time.Time{} },
		ready:     func(string, time.Time) {},
		failed:    func(string, string) {},
	}
}

func TestAHostWithARunningShellOnlySaysTheUpdateIsReady(t *testing.T) {
	t.Parallel()
	exe, running := installedOver(t)
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	var readies int

	pollTwice(t, func(ctx context.Context, polls <-chan time.Time) {
		deps := idleUpdateDeps()
		deps.shells = func() bool { return true }
		deps.ready = func(string, time.Time) { readies++ }
		w := hostUpdateWatch(exe, running, r, deps)
		w.Polls = polls
		w.Run(ctx)
	})

	require.Equal(t, 1, readies)
	require.Zero(t, f.preflights)
}

func TestAHostRestartOntoABinaryThatNowResolvesElsewhereIsRefused(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		chief    bool
		retarget bool
		wantErr  bool
	}{
		"same target":           {},
		"retargeted":            {retarget: true, wantErr: true},
		"retargeted chief host": {chief: true, retarget: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			v1 := filepath.Join(dir, "v1", "anvil")
			v2 := filepath.Join(dir, "v2", "anvil")
			for _, bin := range []string{v1, v2} {
				require.NoError(t, os.MkdirAll(filepath.Dir(bin), 0o700))
				require.NoError(t, os.WriteFile(bin, nil, 0o700))
			}
			link := filepath.Join(dir, "anvil")
			require.NoError(t, os.Symlink(v1, link))
			resolved, err := filepath.EvalSymlinks(link)
			require.NoError(t, err)
			f := &fakeRestartHost{builds: []string{"b2"}, exe: link, key: hosts.Key(resolved, "/data", "/repo")}
			if tc.chief {
				f.key = hosts.ChiefKey
			}
			if tc.retarget {
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.Symlink(v2, link))
			}
			r := f.restart()

			err = r.start(t.Context())

			if !tc.wantErr {
				require.NoError(t, err)
				waitReady(t, r)
				return
			}
			var wire *api.Error
			require.ErrorAs(t, err, &wire)
			require.Equal(t, api.ReasonPreflightFailed, wire.Reason)
			// Windows expands a short temp path (RUNNER~1) when resolving.
			resolvedV2, err := filepath.EvalSymlinks(v2)
			require.NoError(t, err)
			require.Contains(t, wire.Message, resolvedV2)
			require.False(t, f.drained)
		})
	}
}

func TestAWaitedRestartReturnsOnceTheExecIsUnderWay(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()

	require.NoError(t, r.startAndWait(t.Context()))

	require.Equal(t, "/bin/anvil", waitReady(t, r))
}

func TestAWaitedRestartWhoseDrainFailsSaysTheDrainFailed(t *testing.T) {
	t.Parallel()
	carry := errors.New("carry prompts: disk full")
	f := &fakeRestartHost{builds: []string{"b2"}, drainErr: carry}
	r := f.restart()

	err := r.startAndWait(t.Context())

	require.ErrorIs(t, err, carry)
	require.ErrorContains(t, err, "the restart's drain failed")
	require.True(t, f.resumed)
	require.True(t, r.idle())
}

func TestAWaitedRestartWhoseBinaryFailsAfterTheDrainSaysWhy(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2", "b3"}, failFrom: 2}
	r := f.restart()

	err := r.startAndWait(t.Context())

	require.ErrorContains(t, err, "new binary failed its check")
	require.True(t, f.resumed)
}

func TestAWaitedRestartStoppedMidDrainReturns(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	draining, release := blockDrain(r)
	done := make(chan error, 1)
	go func() { done <- r.startAndWait(t.Context()) }()
	<-draining

	r.stop()
	release()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the waited restart never returned after a stop")
	}
}

func TestAWaitedRestartGivesUpWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	f := &fakeRestartHost{builds: []string{"b2"}}
	r := f.restart()
	draining, release := blockDrain(r)
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.startAndWait(ctx) }()
	<-draining

	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the waited restart never returned after its context ended")
	}
}

func TestABusyHostWithNoShellRestartsOnceTheUpdateHasWaited(t *testing.T) {
	t.Parallel()
	exe, running := installedOver(t)
	f := &fakeRestartHost{builds: []string{"b2"}, exe: exe}
	r := f.restart()
	deps := idleUpdateDeps()
	deps.busy = func() bool { return true }
	polls := make(chan time.Time)
	checks := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	w := hostUpdateWatch(exe, running, r, deps)
	w.Polls = polls
	w.Checks = checks
	go func() {
		w.Run(ctx)
		close(done)
	}()
	start := time.Now()
	polls <- start
	polls <- start.Add(time.Minute)
	checks <- start.Add(time.Minute + hosts.UpdateDelay)

	require.Equal(t, exe, waitReady(t, r))
	cancel()
	<-done
}
