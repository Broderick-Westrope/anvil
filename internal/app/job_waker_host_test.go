package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/shell"
	"github.com/stretchr/testify/require"
)

func (f *wakerFixture) checkAllNow(t *testing.T) (tries, wakes int) {
	t.Helper()
	f.waker.checkAll(t.Context())
	require.True(t, f.waker.wait(t.Context()))
	return f.agent.counts()
}

func noChief() string { return "" }

func TestJobWaker_HostWakesAnUnviewedSessionOfItsDirectory(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, noChief)
	f.startLoop(t)

	f.complete("J-top", topSession)

	f.requireWakes(t, 1)
}

func TestJobWaker_HostWakesWithAWakingChildResult(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, noChief)
	f.waker.shellWakes.Store(false)

	f.store.AddChildResult(jobevents.ChildResult{CallID: "call", SessionID: topSession, Wake: jobevents.WakeFree})

	_, wakes := f.checkAllNow(t)
	require.Equal(t, 1, wakes)
}

func TestJobWaker_HostLeavesSessionsOfAnotherDirectory(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, noChief)

	f.complete("J-elsewhere", elsewhereSession)

	tries, _ := f.checkAllNow(t)
	require.Zero(t, tries)
}

func TestJobWaker_ChiefHostWakesOnlyTheChief(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, func() string { return topSession })

	f.complete("J-sibling", siblingSession)
	tries, _ := f.checkAllNow(t)
	require.Zero(t, tries, "the chief host runs no other session of its directory")

	f.complete("J-top", topSession)
	_, wakes := f.checkAllNow(t)
	require.Equal(t, 1, wakes)
}

func TestJobWaker_HostLeavesASessionAClientNavigatedAwayFrom(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, noChief)
	f.waker.SetClientPresence("window", topSession, Presence{Open: true})
	f.waker.SetClientPresence("window", topSession, Presence{Open: false})

	f.complete("J-top", topSession)
	tries, _ := f.checkAllNow(t)
	require.Zero(t, tries)

	f.startLoop(t)
	f.waker.ForgetClient("window")
	f.requireWakes(t, 1)
}

func TestJobWaker_HostLeavesASessionAViewerIsTypingIn(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, noChief)
	f.waker.SetClientPresence("window", topSession, Presence{Open: true, HasDraft: true})

	f.complete("J-top", topSession)

	tries, _ := f.checkAllNow(t)
	require.Zero(t, tries)
}

func TestJobWaker_StandaloneLeavesAnUnviewedSession(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)

	f.complete("J-top", topSession)

	tries, _ := f.checkAllNow(t)
	require.Zero(t, tries)
	tries, _ = f.checkNow(t, topSession)
	require.Zero(t, tries)
}

func TestJobWaker_HostLeavesAnotherInstancesEvent(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	q := db.New(conn)
	key, err := q.CreateBackgroundJob(t.Context(), db.CreateBackgroundJobParams{
		SessionID: topSession, Origin: string(shell.OriginExplicit), Command: "make", WorkingDir: hostDir, InstanceID: "old",
	})
	require.NoError(t, err)
	require.NoError(t, q.CreateBackgroundJobEvent(t.Context(), db.CreateBackgroundJobEventParams{
		ID: "old-1", JobID: key, Kind: string(jobevents.KindCompleted),
	}))

	store := jobevents.NewStore(nil)
	require.NoError(t, store.Persist(t.Context(), q, "host"))
	t.Cleanup(func() { store.Close(t.Context()) })
	f := newWakerFixtureOn(t, store)
	f.waker.enableHostWakes(hostDir, noChief)
	require.True(t, store.HasPending(topSession, nil), "the row loaded for job %s", jobstore.FormatID(key))

	tries, _ := f.checkAllNow(t)
	require.Zero(t, tries, "another instance's row waits for its session to be opened")
	tries, _ = f.checkNow(t, topSession)
	require.Zero(t, tries)

	f.startLoop(t)
	f.waker.SetClientPresence("window", topSession, Presence{Open: true})
	f.requireWakes(t, 1)
}

func TestJobWaker_ALeadTakesAnEventFromBeforeAQuit(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	q := db.New(conn)
	key, err := q.CreateBackgroundJob(t.Context(), db.CreateBackgroundJobParams{
		SessionID: childSession, Origin: string(shell.OriginExplicit), Command: "gh pr checks --watch", WorkingDir: hostDir, InstanceID: "old",
	})
	require.NoError(t, err)
	require.NoError(t, q.CreateBackgroundJobEvent(t.Context(), db.CreateBackgroundJobEventParams{
		ID: "old-1", JobID: key, Kind: string(jobevents.KindCompleted),
	}))

	store := jobevents.NewStore(nil)
	require.NoError(t, store.Persist(t.Context(), q, "host"))
	t.Cleanup(func() { store.Close(t.Context()) })
	f := newWakerFixtureOn(t, store)
	f.agent.leads = map[string]struct{}{childSession: {}}
	f.waker.enableHostWakes(hostDir, func() string { return topSession })

	f.checkAllNow(t)

	require.Equal(t, 1, f.agent.leadWakeCount(), "the old host's event reaches the lead rule")
	tries, _ := f.agent.counts()
	require.Zero(t, tries)
}

func TestEnableHostWakes_ScopesToTheDirectoryOrTheChief(t *testing.T) {
	t.Parallel()
	store, err := config.Init(t.TempDir(), "", false)
	require.NoError(t, err)
	f := newWakerFixture(t)
	app := &App{config: store, jobWaker: f.waker}

	app.EnableHostWakes(hostDir + "/")
	f.complete("J-sibling", siblingSession)
	_, wakes := f.checkAllNow(t)
	require.Equal(t, 1, wakes)

	store.Overrides().ChiefSessionID = topSession
	f.complete("J-sibling", siblingSession)
	f.complete("J-top", topSession)
	_, wakes = f.checkAllNow(t)
	require.Equal(t, 2, wakes, "a chief host wakes only the chief")
}

func TestJobWaker_HostMatchesASessionDirectoryThroughASymlink(t *testing.T) {
	t.Parallel()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(real, link))
	store := jobevents.NewStore(func(string) (string, bool) { return topSession, true })
	f := newWakerFixtureOn(t, store)
	f.waker.sessions = fakeSessions{topSession: {ID: topSession, WorkingDir: link}}
	resolved, err := filepath.EvalSymlinks(real)
	require.NoError(t, err)
	f.waker.enableHostWakes(resolved, noChief)

	f.complete("J-top", topSession)

	_, wakes := f.checkAllNow(t)
	require.Equal(t, 1, wakes)
}

func TestJobWaker_OpeningASessionTheHostCouldWakeChecksItAgain(t *testing.T) {
	t.Parallel()
	f := newWakerFixture(t)
	f.waker.enableHostWakes(hostDir, noChief)
	f.agent.setErr(agent.ErrSessionBusy)
	f.startLoop(t)
	f.complete("J-top", topSession)
	require.Eventually(t, func() bool {
		tries, _ := f.agent.counts()
		return tries > 0
	}, 5*time.Second, 5*time.Millisecond)
	require.True(t, f.waker.wait(t.Context()))
	_, wakes := f.agent.counts()
	require.Zero(t, wakes)

	f.agent.setErr(nil)
	f.waker.SetClientPresence("window", topSession, Presence{Open: true})

	f.requireWakes(t, 1)
}
