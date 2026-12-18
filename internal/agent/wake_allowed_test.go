package agent

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/jobevents"
)

// allWake lets every notice through, as an unbranched session's do.
func allWake(string) bool { return true }

func TestAWakeIsAllowedForAShellEventWhenShellWakesAreOn(t *testing.T) {
	t.Parallel()
	env := testEnv(t)
	sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
	require.NoError(t, err)
	store, owners := newJobEventsStore()
	a := wakeAgentWith(env, &dispatchModel{}, store, true).(*sessionAgent)
	owners.set("J01", sess.ID)
	store.JobCompleted(completedJob("J01", sess.ID), "")

	require.True(t, a.WakeAllowed(sess.ID, allWake))
}

func TestAWakeIsNotAllowedPastItsCaps(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		shellWakes bool
		setup      func(t *testing.T, a *sessionAgent, sessionID string, owners *jobOwners, store *jobevents.Store)
	}{
		"cancelled with Esc": {
			shellWakes: true,
			setup: func(_ *testing.T, a *sessionAgent, sessionID string, _ *jobOwners, _ *jobevents.Store) {
				a.Cancel(sessionID)
			},
		},
		"woken three times in a row": {
			shellWakes: true,
			setup: func(t *testing.T, a *sessionAgent, sessionID string, owners *jobOwners, store *jobevents.Store) {
				for i := range maxConsecutiveWakes {
					id := fmt.Sprintf("J1%d", i)
					owners.set(id, sessionID)
					store.JobCompleted(completedJob(id, sessionID), "")
					_, err := a.RunWake(dispatchCtx(t), SessionAgentCall{SessionID: sessionID, NonInteractive: true}, allowWake)
					require.NoError(t, err)
				}
			},
		},
		"a shell event with shell wakes off": {},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := testEnv(t)
			sess, err := env.sessions.Create(t.Context(), "Parent", t.TempDir())
			require.NoError(t, err)
			store, owners := newJobEventsStore()
			a := wakeAgentWith(env, &dispatchModel{}, store, tc.shellWakes).(*sessionAgent)
			if tc.setup != nil {
				tc.setup(t, a, sess.ID, owners, store)
			}
			owners.set("J01", sess.ID)
			store.JobCompleted(completedJob("J01", sess.ID), "")

			require.False(t, a.WakeAllowed(sess.ID, allWake))
		})
	}
}
