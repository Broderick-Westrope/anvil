package agent

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/testutil/dbtest"
)

func newRunnerDB(t *testing.T) *db.Queries {
	t.Helper()
	dataDir := dbtest.DataDir(t)
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	return db.New(conn)
}

func otherProcess(t *testing.T, q db.Querier) *admission {
	t.Helper()
	pid := os.Getppid()
	token, _ := jobstore.StartToken(pid)
	a := newAdmission(t.Context())
	a.runners = jobstore.NewSessionRunners(q, jobstore.Runner{InstanceID: "other", PID: pid, StartToken: token})
	return a
}

func thisProcess(t *testing.T, q db.Querier) *admission {
	t.Helper()
	a := newAdmission(t.Context())
	a.runners = jobstore.NewSessionRunners(q, jobstore.Runner{InstanceID: "me", PID: os.Getpid(), StartToken: jobstore.SelfStartToken})
	return a
}

func runBlocked(t *testing.T, a *admission, id string) (release func(), done <-chan error) {
	t.Helper()
	entered, unblock := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := a.submit(t.Context(), id, submission{prompt: "hold", run: func(context.Context) (*fantasy.AgentResult, error) {
			close(entered)
			<-unblock
			return nil, nil
		}})
		result <- err
	}()
	<-entered
	return func() { close(unblock) }, result
}

func noRun(context.Context) (*fantasy.AgentResult, error) { return nil, nil }

func TestAdmissionRefusesASessionAnotherLiveProcessRuns(t *testing.T) {
	t.Parallel()
	tests := map[string]func(t *testing.T, a *admission) error{
		"submit": func(t *testing.T, a *admission) error {
			_, err := a.submit(t.Context(), "s", submission{prompt: "hi", run: noRun})
			return err
		},
		"submitDetached": func(t *testing.T, a *admission) error {
			_, err := a.submitDetached(t.Context(), "s", submission{prompt: "hi", run: noRun})
			return err
		},
		"claimIdle": func(t *testing.T, a *admission) error {
			_, err := a.claimIdle(t.Context(), "s", func() error { return nil })
			return err
		},
	}
	for name, admit := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newRunnerDB(t)
			release, done := runBlocked(t, otherProcess(t, q), "s")
			defer func() { release(); require.NoError(t, <-done) }()

			a := thisProcess(t, q)
			err := admit(t, a)
			require.ErrorIs(t, err, ErrWrongHost)
			var wrong *WrongHostError
			require.ErrorAs(t, err, &wrong)
			require.Equal(t, os.Getppid(), wrong.PID)
			require.False(t, a.busy("s"))
			require.Empty(t, a.queuedItems("s"))
		})
	}
}

func requireWrongHost(t *testing.T, a *admission, id string) {
	t.Helper()
	_, err := a.submit(t.Context(), id, submission{prompt: "hi", run: noRun})
	require.ErrorIs(t, err, ErrWrongHost)
}

func TestAdmissionKeepsTheClaimUntilTheQueueEmpties(t *testing.T) {
	t.Parallel()
	q := newRunnerDB(t)
	holder := otherProcess(t, q)
	release, done := runBlocked(t, holder, "s")
	queued, unblock := make(chan struct{}), make(chan struct{})
	_, err := holder.submitDetached(t.Context(), "s", submission{prompt: "next", run: func(context.Context) (*fantasy.AgentResult, error) {
		close(queued)
		<-unblock
		return nil, nil
	}})
	require.NoError(t, err)
	me := thisProcess(t, q)

	release()
	<-queued
	requireWrongHost(t, me, "s")

	close(unblock)
	require.NoError(t, <-done)
	_, err = me.submit(t.Context(), "s", submission{prompt: "hi", run: noRun})
	require.NoError(t, err)
}

func TestAdmissionReleasesTheClaimOfARefusedWake(t *testing.T) {
	t.Parallel()
	q := newRunnerDB(t)
	_, err := otherProcess(t, q).claimIdle(t.Context(), "s", func() error { return ErrWakeNotAllowed })
	require.ErrorIs(t, err, ErrWakeNotAllowed)

	_, err = thisProcess(t, q).submit(t.Context(), "s", submission{prompt: "hi", run: noRun})
	require.NoError(t, err)
}

func TestAdmissionKeepsTheClaimOfWorkQueuedBehindAHold(t *testing.T) {
	t.Parallel()
	q := newRunnerDB(t)
	holder := otherProcess(t, q)
	unhold := holder.reserve([]string{"s"})
	ran := make(chan struct{})
	_, err := holder.submitDetached(t.Context(), "s", submission{prompt: "held", run: func(context.Context) (*fantasy.AgentResult, error) {
		close(ran)
		return nil, nil
	}})
	require.NoError(t, err)
	me := thisProcess(t, q)
	requireWrongHost(t, me, "s")

	unhold()
	<-ran
	require.Eventually(t, func() bool {
		_, err := me.submit(t.Context(), "s", submission{prompt: "hi", run: noRun})
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
}

func TestAdmissionDoesNotClaimChildSessions(t *testing.T) {
	t.Parallel()
	q := newRunnerDB(t)
	a := thisProcess(t, q)
	_, err := a.submit(t.Context(), "parent", submission{prompt: "hi", run: func(context.Context) (*fantasy.AgentResult, error) {
		return a.submitAwait(t.Context(), "child", submission{prompt: "task", run: func(context.Context) (*fantasy.AgentResult, error) {
			_, err := q.GetSessionRunner(t.Context(), "child")
			require.ErrorIs(t, err, sql.ErrNoRows)
			row, err := q.GetSessionRunner(t.Context(), "parent")
			require.NoError(t, err)
			require.Equal(t, "me", row.InstanceID)
			return nil, nil
		}})
	}})
	require.NoError(t, err)
	_, err = q.GetSessionRunner(t.Context(), "parent")
	require.ErrorIs(t, err, sql.ErrNoRows, "the parent's claim is released once it goes idle")
}

func TestCoordinatorRunRefusesASessionAnotherLiveProcessRuns(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	q := db.New(env.conn)
	sess, err := env.sessions.Create(t.Context(), "Held", env.workingDir)
	require.NoError(t, err)
	_, err = otherProcess(t, q).claimIdle(t.Context(), sess.ID, func() error { return nil })
	require.NoError(t, err)

	me := jobstore.Runner{InstanceID: "me", PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
	coord, _ := newReloadTestCoordinator(t, env)
	WithRunnerClaims(jobstore.NewSessionRunners(q, me))(coord)
	_, err = coord.Run(t.Context(), sess.ID, "hi")
	var wrong *WrongHostError
	require.ErrorAs(t, err, &wrong)
	require.Equal(t, os.Getppid(), wrong.PID)
}

func TestAdmissionTellsItsClaimObserverWhatItHolds(t *testing.T) {
	t.Parallel()
	a := thisProcess(t, newRunnerDB(t))
	heard := make(chan []string, 4)
	a.setClaimObserver(func() { heard <- a.claimedSessions() })

	release, done := runBlocked(t, a, "s")
	require.Equal(t, []string{"s"}, <-heard)
	require.Equal(t, []string{"s"}, a.claimedSessions())

	release()
	require.NoError(t, <-done)
	require.Empty(t, <-heard)
	require.Empty(t, a.claimedSessions())
}

func TestAdmissionHoldsAClaimUntilItsLastClaimantEnds(t *testing.T) {
	t.Parallel()
	q := newRunnerDB(t)
	a := thisProcess(t, q)
	first, err := a.claimRunner(t.Context(), "s")
	require.NoError(t, err)
	second, err := a.claimRunner(t.Context(), "s")
	require.NoError(t, err)

	first()
	_, err = q.GetSessionRunner(t.Context(), "s")
	require.NoError(t, err, "the second claimant still holds the claim")
	require.Equal(t, []string{"s"}, a.claimedSessions())

	second()
	_, err = q.GetSessionRunner(t.Context(), "s")
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.Empty(t, a.claimedSessions())
}

// Not parallel: it captures the default logger.
func TestAdmissionLogsAClaimItCannotRelease(t *testing.T) {
	logs := captureLogs(t)
	dataDir := dbtest.DataDir(t)
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	a := thisProcess(t, db.New(conn))
	done, err := a.claimRunner(t.Context(), "s")
	require.NoError(t, err)

	require.NoError(t, conn.Close())
	done()
	require.Contains(t, logs.String(), "Releasing session claim")
	require.Empty(t, a.claimedSessions())
}
