package restart_test

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/Broderick-Westrope/anvil/internal/testutil/dbtest"
)

func newStore(t *testing.T) *restart.Store {
	t.Helper()
	s, _ := newStoreConn(t)
	return s
}

func newStoreConn(t *testing.T) (*restart.Store, *sql.DB) {
	t.Helper()
	dataDir := dbtest.DataDir(t)
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dataDir)) })
	return restart.NewStore(db.New(conn)), conn
}

func owner(instanceID string) jobstore.Runner {
	return jobstore.Runner{InstanceID: instanceID, PID: os.Getpid(), StartToken: jobstore.SelfStartToken}
}

func TestMarkersRoundTripPerInstance(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	want := restart.Marker{
		Owner: owner("inst-a"), SessionID: "s1", TurnID: "e1.t3", AssistantMessageID: "m1", LeafMessageID: "m2",
		CallID: "m0$$call", LastStepFinished: true, DueToCompact: true, AgentType: "orchestrator",
		Provider: "anthropic", Model: "claude", Wake: true, HarnessPrompt: true, UserTurn: true,
		Unwatched: true, ContinuesUserTurn: true,
		DeferredCalls: []restart.DeferredCall{
			{ToolCallID: "tc1", ToolName: "task", Input: `{"prompt":"go"}`},
			{ToolCallID: "tc2", ToolName: "edit", Input: `{"file_path":"a"}`, HooksRan: true, HookContext: "ctx", HookMetadata: `{"hook_count":1}`},
		},
	}
	require.NoError(t, s.SaveMarker(ctx, want))
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-b"), SessionID: "s2"}))

	got, err := s.Markers(ctx, "inst-a")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.NotZero(t, got[0].ID)
	require.WithinDuration(t, time.Now(), got[0].CreatedAt, time.Minute)
	want.ID = got[0].ID
	want.CreatedAt = got[0].CreatedAt
	require.Equal(t, want, got[0])
}

func TestAttemptCountsEachResumeTry(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst"), SessionID: "s1"}))
	markers, err := s.Markers(ctx, "inst")
	require.NoError(t, err)

	for want := 1; want <= 3; want++ {
		n, err := s.Attempt(ctx, markers[0].ID)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
	require.NoError(t, s.DeleteMarker(ctx, markers[0].ID))
	markers, err = s.Markers(ctx, "inst")
	require.NoError(t, err)
	require.Empty(t, markers)
}

func TestAttemptCarriedCountsEachRestoreTry(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.CarryPrompts(ctx, owner("inst"), []restart.Prompt{{SessionID: "s1", Prompt: "p", Text: "p"}}))
	prompts, err := s.Prompts(ctx, "inst")
	require.NoError(t, err)

	for want := 1; want <= 3; want++ {
		n, err := s.AttemptCarried(ctx, prompts[0].ID)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
}

func TestHasCallMarker(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst"), SessionID: "child", CallID: "m$$c1"}))

	has, err := s.HasCallMarker(ctx, "m$$c1")
	require.NoError(t, err)
	require.True(t, has)
	has, err = s.HasCallMarker(ctx, "m$$c2")
	require.NoError(t, err)
	require.False(t, has)
}

func TestCarriedPromptsKeepTheirOrderAndInput(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	first := restart.Prompt{
		SessionID: "s1", Prompt: "<skill>x</skill> one", Text: "/x one", Skills: []string{"go-style"},
		Attachments: []message.Attachment{{FilePath: "/tmp/a.txt", FileName: "a.txt", MimeType: "text/plain", Content: []byte("hi")}},
	}
	second := restart.Prompt{SessionID: "s1", Prompt: "two", Text: "two", Paused: true}
	require.NoError(t, s.CarryPrompts(ctx, owner("inst"), []restart.Prompt{first}))
	require.NoError(t, s.CarryPrompts(ctx, owner("inst"), []restart.Prompt{second}))
	require.NoError(t, s.CarryPrompts(ctx, owner("other"), []restart.Prompt{{SessionID: "s9", Prompt: "theirs"}}))

	got, err := s.Prompts(ctx, "inst")
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.WithinDuration(t, time.Now(), got[0].CreatedAt, time.Minute)
	first.ID, second.ID = got[0].ID, got[1].ID
	first.CreatedAt, second.CreatedAt = got[0].CreatedAt, got[1].CreatedAt
	require.Equal(t, []restart.Prompt{first, second}, got)

	require.NoError(t, s.DeleteCarried(ctx, got[0].ID))
	got, err = s.Prompts(ctx, "inst")
	require.NoError(t, err)
	require.Equal(t, []restart.Prompt{second}, got)
}

func TestCarriedSteersAndGrantsAreTakenOnce(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	steers := restart.Steers{RootSessionID: "root", SessionID: "child", Steers: []string{"use v2"}, Reason: "stopped", Client: "local"}
	grants := restart.Grants{SessionID: "s1", AutoApprove: true, Rules: []config.PermissionRule{
		{ToolPattern: "bash", SubRules: []config.PermissionSubRule{{InputPattern: "git *", Action: config.PermissionAllow}}},
	}}
	require.NoError(t, s.CarrySteers(ctx, owner("inst"), []restart.Steers{steers}))
	require.NoError(t, s.CarryGrants(ctx, owner("inst"), []restart.Grants{grants}))

	gotSteers, err := s.TakeSteers(ctx, "inst", func(string) bool { return true })
	require.NoError(t, err)
	require.Equal(t, []restart.Steers{steers}, gotSteers)
	gotGrants, err := s.TakeGrants(ctx, "inst", func(string) bool { return true })
	require.NoError(t, err)
	require.Equal(t, []restart.Grants{grants}, gotGrants)

	gotSteers, err = s.TakeSteers(ctx, "inst", func(string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, gotSteers)
	gotGrants, err = s.TakeGrants(ctx, "inst", func(string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, gotGrants)
}

func TestCallMarkerFindsATaskCallsMarker(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	want := restart.Marker{Owner: owner("inst"), SessionID: "child", CallID: "m0$$call", DeferredCalls: []restart.DeferredCall{{ToolCallID: "tc", ToolName: "task"}}}
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst"), SessionID: "top"}))
	require.NoError(t, s.SaveMarker(ctx, want))

	got, ok, err := s.CallMarker(ctx, "m0$$call")
	require.NoError(t, err)
	require.True(t, ok)
	want.ID = got.ID
	want.CreatedAt = got.CreatedAt
	require.Equal(t, want, got)

	_, ok, err = s.CallMarker(ctx, "m0$$other")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestOwnersListsEveryInstanceThatLeftSomethingOnce(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "s1"}))
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "s2"}))
	require.NoError(t, s.CarryPrompts(ctx, owner("inst-b"), []restart.Prompt{{SessionID: "s3", Text: "hi"}}))

	owners, err := s.Owners(ctx)

	require.NoError(t, err)
	require.Equal(t, []jobstore.Runner{owner("inst-a"), owner("inst-b")}, owners)
}

func TestDeferredToolCallIDsListsASessionsDeferredCallsInEveryMarker(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "s1", DeferredCalls: []restart.DeferredCall{{ToolCallID: "tc1"}, {ToolCallID: "tc2"}}}))
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-b"), SessionID: "s1", DeferredCalls: []restart.DeferredCall{{ToolCallID: "tc3"}}}))
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "s2", DeferredCalls: []restart.DeferredCall{{ToolCallID: "tc9"}}}))

	got, err := s.DeferredToolCallIDs(ctx, "s1")

	require.NoError(t, err)
	require.Equal(t, []string{"tc1", "tc2", "tc3"}, got)
}

func TestCarryPromptsWritesNoneWhenOneFails(t *testing.T) {
	t.Parallel()
	s, conn := newStoreConn(t)
	ctx := t.Context()
	_, err := conn.ExecContext(ctx, `CREATE TRIGGER refuse_bad BEFORE INSERT ON restart_carry
		WHEN NEW.session_id = 'bad' BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)

	err = s.CarryPrompts(ctx, owner("inst"), []restart.Prompt{
		{SessionID: "s1", Prompt: "one", Text: "one"},
		{SessionID: "bad", Prompt: "two", Text: "two"},
	})

	require.ErrorContains(t, err, "refused")
	got, err := s.Prompts(ctx, "inst")
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestTakeLeavesWhatItsFilterRefuses(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.CarryGrants(ctx, owner("inst"), []restart.Grants{{SessionID: "here", AutoApprove: true}, {SessionID: "there"}}))
	require.NoError(t, s.CarrySteers(ctx, owner("inst"), []restart.Steers{{RootSessionID: "here"}, {RootSessionID: "there"}}))
	here := func(sessionID string) bool { return sessionID == "here" }

	grants, err := s.TakeGrants(ctx, "inst", here)
	require.NoError(t, err)
	steers, err := s.TakeSteers(ctx, "inst", here)
	require.NoError(t, err)

	require.Equal(t, []restart.Grants{{SessionID: "here", AutoApprove: true}}, grants)
	require.Equal(t, []restart.Steers{{RootSessionID: "here"}}, steers)
	everywhere := func(string) bool { return true }
	grants, err = s.TakeGrants(ctx, "inst", everywhere)
	require.NoError(t, err)
	require.Equal(t, []restart.Grants{{SessionID: "there"}}, grants)
	steers, err = s.TakeSteers(ctx, "inst", everywhere)
	require.NoError(t, err)
	require.Equal(t, []restart.Steers{{RootSessionID: "there"}}, steers)
}

func TestDeleteBeforeDeletesOnlyTheInstancesOlderRows(t *testing.T) {
	t.Parallel()
	s, conn := newStoreConn(t)
	ctx := t.Context()
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst"), SessionID: "old"}))
	require.NoError(t, s.CarryPrompts(ctx, owner("inst"), []restart.Prompt{{SessionID: "old"}}))
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("other"), SessionID: "old"}))
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	for _, table := range []string{"resume_markers", "restart_carry"} {
		_, err := conn.ExecContext(ctx, "UPDATE "+table+" SET created_at = ?", old)
		require.NoError(t, err)
	}
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst"), SessionID: "new"}))
	require.NoError(t, s.CarryPrompts(ctx, owner("inst"), []restart.Prompt{{SessionID: "new"}}))

	require.NoError(t, s.DeleteBefore(ctx, "inst", time.Now().Add(-time.Hour)))

	markers, err := s.Markers(ctx, "inst")
	require.NoError(t, err)
	require.Len(t, markers, 1)
	require.Equal(t, "new", markers[0].SessionID)
	prompts, err := s.Prompts(ctx, "inst")
	require.NoError(t, err)
	require.Len(t, prompts, 1)
	require.Equal(t, "new", prompts[0].SessionID)
	others, err := s.Markers(ctx, "other")
	require.NoError(t, err)
	require.Len(t, others, 1)
}
