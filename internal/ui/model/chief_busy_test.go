package model

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/herdr"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/dialog"
	"github.com/stretchr/testify/require"
)

// chiefHerdrWorkspace is a chief window whose leads keep the agent busy
// while the chief's own turn may not be running.
type chiefHerdrWorkspace struct {
	*herdrWorkspace
	foreground bool
}

func (chiefHerdrWorkspace) ChiefSessionID() string        { return "chief" }
func (w chiefHerdrWorkspace) AgentIsForegroundBusy() bool { return w.foreground }

func TestHerdrStateInAChiefWindowFollowsTheChiefsOwnTurn(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		foreground bool
		want       herdr.Status
	}{
		"leads running, chief idle": {want: herdr.StatusIdle},
		"chief working":             {foreground: true, want: herdr.StatusWorking},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, ws := newHerdrTestUI(t)
			ws.ready, ws.busy = true, true
			u.com.Workspace = chiefHerdrWorkspace{herdrWorkspace: ws, foreground: tc.foreground}
			u.session = &session.Session{ID: "chief"}

			require.Equal(t, tc.want, u.herdrSnapshot().Status)
		})
	}
}

type chiefMetadataWorkspace struct {
	*metadataWorkspace
	foreground bool
}

func (chiefMetadataWorkspace) ChiefSessionID() string        { return "chief" }
func (w chiefMetadataWorkspace) AgentIsForegroundBusy() bool { return w.foreground }

func (chiefMetadataWorkspace) AgentRunningBackgroundTasks(string) []agent.BackgroundTask {
	return nil
}

func TestRunningLeadsDontLockTheChiefsReasoningEffort(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		foreground bool
		want       int
	}{
		"leads running, chief idle": {want: 1},
		"chief working":             {foreground: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			u, ws := newMetadataTestUI(&session.Session{ID: "chief", LeafMessageID: "leaf"})
			ws.busy = true
			u.com.Workspace = chiefMetadataWorkspace{metadataWorkspace: ws, foreground: tc.foreground}

			dispatch(u, dialog.ActionSelectReasoningEffort{Effort: "high"})

			require.Len(t, ws.entries, tc.want)
			if tc.want > 0 {
				require.Equal(t, message.MessageTypeThinkingLevelChange, ws.entries[0].params.MessageType)
			}
		})
	}
}
