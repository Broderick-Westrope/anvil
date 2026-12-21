package workspace_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	"github.com/Broderick-Westrope/anvil/internal/app"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/shell"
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
		live          bool
		runningHere   bool
		want          session.LeadState
		wantElsewhere bool
	}{
		"a live owner":         {live: true, want: session.LeadWorking, wantElsewhere: true},
		"a dead owner":         {live: false, want: session.LeadInterrupted},
		"this process runs it": {live: true, runningHere: true, want: session.LeadWorking},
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
			coord := &leadsCoordinator{
				running: map[string]bool{lead.ID: tt.runningHere},
				live:    map[string]bool{"owner": tt.live},
			}
			w := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, Messages: f.Messages, AgentCoordinator: coord}, f.Config)

			got, err := w.ChiefLeads(f.Context, chief.ID)

			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, tt.want, got[0].Display)
			require.Equal(t, tt.wantElsewhere, got[0].RunsElsewhere)
			require.True(t, got[0].Running, "the stored row is left as read")
		})
	}
}

func TestChiefLeadsNamesTheToolARunningLeadIsOn(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	running, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
	require.NoError(t, err)
	stopped, err := f.Sessions.CreateTaskSession(f.Context, "msg-2$$call-2", chief.ID, "Tidy the docs")
	require.NoError(t, err)
	streaming, err := f.Sessions.CreateTaskSession(f.Context, "msg-3$$call-3", chief.ID, "Write the notes")
	require.NoError(t, err)
	wordy, err := f.Sessions.CreateTaskSession(f.Context, "msg-4$$call-4", chief.ID, "Explain the build")
	require.NoError(t, err)
	inputs := map[string]string{
		wordy.ID:     `{"command":"make","description":"` + strings.Repeat("x", 130) + `"}`,
		running.ID:   `{"command":"go build ./...","description":"\n Build the binary \nthen test it"}`,
		stopped.ID:   `{"command":"go build ./...","description":"Build the binary"}`,
		streaming.ID: `{"command":"go bu`,
	}
	for _, lead := range []session.Session{running, stopped, streaming, wordy} {
		_, err := f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
			SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
		}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
		require.NoError(t, err)
		_, err = f.Messages.Create(f.Context, lead.ID, message.CreateMessageParams{
			Role: message.Assistant,
			Parts: []message.ContentPart{
				message.ToolCall{ID: "t1", Name: "view", Finished: true},
				message.ToolCall{ID: "t2", Name: "bash", Input: inputs[lead.ID], Finished: lead.ID != streaming.ID},
			},
		})
		require.NoError(t, err)
	}
	coord := &leadsCoordinator{running: map[string]bool{running.ID: true, streaming.ID: true, wordy.ID: true}}
	w := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, Messages: f.Messages, AgentCoordinator: coord}, f.Config)

	got, err := w.ChiefLeads(f.Context, chief.ID)

	require.NoError(t, err)
	require.Len(t, got, 4)
	byID := map[string]workspace.ChiefLead{}
	for _, lead := range got {
		byID[lead.SessionID] = lead
	}
	require.Equal(t, "bash", byID[running.ID].CurrentTool, "its latest message's last tool call")
	require.Equal(t, "Build the binary", byID[running.ID].CurrentToolDescription, "the description's first non-empty line")
	require.Empty(t, byID[stopped.ID].CurrentTool, "a stopped lead is on no tool")
	require.Empty(t, byID[stopped.ID].CurrentToolDescription)
	require.Equal(t, "bash", byID[streaming.ID].CurrentTool, "a call whose input is still streaming keeps its name")
	require.Empty(t, byID[streaming.ID].CurrentToolDescription)
	require.Equal(t, strings.Repeat("x", 120), byID[wordy.ID].CurrentToolDescription, "clipped to 120 runes")
}

func TestMarkLeadViewedRecordsTheView(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	w := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, Messages: f.Messages, AgentCoordinator: &leadsCoordinator{}}, f.Config)

	require.NoError(t, w.MarkLeadViewed(f.Context, lead.ID))

	got, err := w.ChiefLeads(f.Context, chief.ID)
	require.NoError(t, err)
	require.NotZero(t, got[0].ViewedAt)
}

func TestAgentCallRunningReadsARowByWhoRunsIt(t *testing.T) {
	t.Parallel()
	running := session.SubagentCall{SessionID: "child", State: session.SubagentCallRunning, InstanceID: "other"}
	ended := running
	ended.State = session.SubagentCallCompleted
	tests := map[string]struct {
		call  session.SubagentCall
		coord *leadsCoordinator
		want  bool
	}{
		"run here":            {call: running, coord: &leadsCoordinator{running: map[string]bool{"child": true}}, want: true},
		"owned by a live one": {call: running, coord: &leadsCoordinator{live: map[string]bool{"other": true}}, want: true},
		"its owner died":      {call: running, coord: &leadsCoordinator{}},
		"ended":               {call: ended, coord: &leadsCoordinator{running: map[string]bool{"child": true}}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := workspace.NewAppWorkspace(&app.App{AgentCoordinator: tc.coord}, nil)
			require.Equal(t, tc.want, w.AgentCallRunning(tc.call))
		})
	}
}

func TestChiefLeadsReadsAToolOnlyFromAnAssistantLeaf(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	_, err = f.Messages.Create(f.Context, lead.ID, message.CreateMessageParams{
		Role:  message.User,
		Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: "bash", Finished: true}},
	})
	require.NoError(t, err)
	coord := &leadsCoordinator{running: map[string]bool{lead.ID: true}}

	tests := map[string]*app.App{
		"a user leaf":      {Sessions: f.Sessions, Messages: f.Messages, AgentCoordinator: coord},
		"no message store": {Sessions: f.Sessions, AgentCoordinator: coord},
	}
	for name, a := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := workspace.NewAppWorkspace(a, f.Config).ChiefLeads(f.Context, chief.ID)

			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, session.LeadWorking, got[0].Display)
			require.Empty(t, got[0].CurrentTool)
		})
	}
}

// failingLeads fails every lead list read.
type failingLeads struct{ session.Service }

func (failingLeads) ChiefLeadsIn(context.Context, string, []string) ([]session.ChiefLead, error) {
	return nil, errors.New("disk gone")
}

func TestLeadsInReadsTheNamedLeadsWithTheirState(t *testing.T) {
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

	got, err := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, AgentCoordinator: coord}, f.Config).LeadsIn(f.Context, chief.ID, []string{lead.ID})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, session.LeadWorking, got[0].Display)

	_, err = workspace.NewAppWorkspace(&app.App{Sessions: failingLeads{f.Sessions}, AgentCoordinator: coord}, f.Config).LeadsIn(f.Context, chief.ID, []string{lead.ID})
	require.EqualError(t, err, "disk gone")
	_, err = workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions}, f.Config).LeadsIn(f.Context, chief.ID, []string{lead.ID})
	require.EqualError(t, err, "agent coordinator not initialized")
}

func TestChiefLeadsSaysWhatOnlyAWaitingLeadWaitsOn(t *testing.T) {
	tests := map[string]struct {
		runningHere bool
		want        session.LeadState
		waitingOn   string
	}{
		"done with its job running": {want: session.LeadWaiting, waitingOn: "job: watch the PR"},
		"woken by its job":          {runningHere: true, want: session.LeadWorking},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := branchfixture.New(t)
			chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
			require.NoError(t, err)
			lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Merge on approval")
			require.NoError(t, err)
			_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
				SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
			}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
			require.NoError(t, err)
			require.NoError(t, f.Sessions.CreateSubagentCall(f.Context, session.SubagentCall{
				ID: "msg-2$$call-2", SessionID: lead.ID, Kind: session.SubagentCallResume, Background: true, State: session.SubagentCallCompleted,
			}))
			mgr := shell.GetBackgroundShellManager()
			bs, err := mgr.Start(context.Background(), t.TempDir(), nil, "sleep 30", "watch the PR")
			require.NoError(t, err)
			id, err := mgr.Publish(t.Context(), bs.ID(), shell.PublishOptions{SessionID: lead.ID, Origin: shell.OriginExplicit})
			require.NoError(t, err)
			t.Cleanup(func() { _ = mgr.Kill(id) })
			coord := &leadsCoordinator{running: map[string]bool{lead.ID: tt.runningHere}}
			w := workspace.NewAppWorkspace(&app.App{Sessions: f.Sessions, Messages: f.Messages, AgentCoordinator: coord}, f.Config)

			got, err := w.ChiefLeads(f.Context, chief.ID)

			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, tt.want, got[0].Display)
			require.Equal(t, tt.waitingOn, got[0].WaitingOn)
		})
	}
}
