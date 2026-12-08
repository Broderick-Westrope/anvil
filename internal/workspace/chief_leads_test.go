package workspace_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

// leadsCoordinator answers the chief window's calls with fixed values.
type leadsCoordinator struct {
	agent.Coordinator
	running  map[string]bool
	live     map[string]bool
	answered []string
	removed  []string
}

func (c *leadsCoordinator) SubagentRunning(child string) bool { return c.running[child] }
func (c *leadsCoordinator) IsForegroundBusy() bool            { return true }

func (c *leadsCoordinator) CallOwnedElsewhere(instanceID string, _ int, _ int64) bool {
	return c.live[instanceID]
}

func (c *leadsCoordinator) AnswerLeadQuestion(_ context.Context, id int64, text string) (int64, error) {
	c.answered = append(c.answered, text)
	return 42, nil
}

func (c *leadsCoordinator) SubagentQueuedMessages(child string) []agent.PendingSteer {
	return []agent.PendingSteer{{ID: "s2", Text: child, From: agent.SteerFromChief}}
}

func (c *leadsCoordinator) RemoveSubagentSteer(child, id string) error {
	c.removed = append(c.removed, child+":"+id)
	return nil
}

func (c *leadsCoordinator) TakeBackSubagentSteer(child, id string) (string, error) {
	return child + ":" + id, nil
}

func TestTheChiefWindowsCallsReachTheCoordinator(t *testing.T) {
	t.Parallel()
	coord := &leadsCoordinator{}
	w := workspace.NewAppWorkspace(&app.App{AgentCoordinator: coord}, nil)

	sentAt, err := w.AnswerLeadQuestion(t.Context(), 3, "Use main.")
	require.NoError(t, err)
	require.Equal(t, int64(42), sentAt)
	require.Equal(t, []string{"Use main."}, coord.answered)
	require.True(t, w.AgentIsForegroundBusy())
	require.Equal(t, []agent.PendingSteer{{ID: "s2", Text: "child", From: agent.SteerFromChief}}, w.AgentSubagentQueuedMessages("child"))
	require.NoError(t, w.AgentRemoveSubagentSteer("child", "s1"))
	require.Equal(t, []string{"child:s1"}, coord.removed)
	text, err := w.AgentTakeBackSubagentSteer("child", "s1")
	require.NoError(t, err)
	require.Equal(t, "child:s1", text)
}

func TestTheChiefWindowsCallsWithoutACoordinator(t *testing.T) {
	t.Parallel()
	w := workspace.NewAppWorkspace(&app.App{}, nil)

	_, err := w.AnswerLeadQuestion(t.Context(), 3, "x")
	require.EqualError(t, err, "agent coordinator not initialized")
	require.False(t, w.AgentIsForegroundBusy())
	require.Nil(t, w.AgentSubagentQueuedMessages("child"))
	require.ErrorIs(t, w.AgentRemoveSubagentSteer("child", "s1"), agent.ErrSteerDelivered)
	_, err = w.AgentTakeBackSubagentSteer("child", "s1")
	require.ErrorIs(t, err, agent.ErrSteerDelivered)
}

func TestChiefLeadsMarksALeadRunningInThisProcess(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	coord := &leadsCoordinator{running: map[string]bool{lead.ID: true}}
	w := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, Messages: f.Messages, AgentCoordinator: coord}, f.Config)

	got, err := w.ChiefLeads(f.Context, chief.ID)

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "Fix the leak", got[0].Title)
	require.Equal(t, session.LeadWorking, got[0].Display, "its row hasn't been written, but its lease is held")
	require.Equal(t, got[0].LastCallStartedAt, got[0].StateSince)
}

func TestChiefLeadsReadsARunningRowByWhetherItsOwnerLives(t *testing.T) {
	tests := map[string]struct {
		live bool
		want session.LeadState
	}{
		"a live owner": {live: true, want: session.LeadWorking},
		"a dead owner": {live: false, want: session.LeadInterrupted},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := branchfixture.New(t)
			chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
			require.NoError(t, err)
			lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
			require.NoError(t, err)
			_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
				SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
			}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
			require.NoError(t, err)
			require.NoError(t, f.Sessions.CreateSubagentCall(f.Context, session.SubagentCall{
				ID: "msg-1$$call-1", SessionID: lead.ID, Kind: session.SubagentCallNew,
				Background: true, State: session.SubagentCallRunning, InstanceID: "owner",
			}))
			coord := &leadsCoordinator{live: map[string]bool{"owner": tt.live}}
			w := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, Messages: f.Messages, AgentCoordinator: coord}, f.Config)

			got, err := w.ChiefLeads(f.Context, chief.ID)

			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, tt.want, got[0].Display)
			require.True(t, got[0].Running, "the stored row is left as read")
		})
	}
}
