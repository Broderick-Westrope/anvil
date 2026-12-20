package restart_test

import (
	"context"
	"database/sql"
	"errors"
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
		Unwatched: true, ContinuesUserTurn: true, CloseLead: true, LastQuestion: 7,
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
	require.NoError(t, s.RefundAttempt(ctx, markers[0].ID))
	n, err := s.Attempt(ctx, markers[0].ID)
	require.NoError(t, err)
	require.Equal(t, 3, n, "a refunded try isn't counted")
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
	require.NoError(t, s.RefundCarried(ctx, prompts[0].ID))
	n, err := s.AttemptCarried(ctx, prompts[0].ID)
	require.NoError(t, err)
	require.Equal(t, 3, n, "a refunded try isn't counted")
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

// brokenMarkers fails every write and list of resume_markers, as a
// database missing the table's newer columns does.
type brokenMarkers struct {
	db.Querier
}

var errNoColumn = errors.New("table resume_markers has no column named close_lead")

func (brokenMarkers) InsertResumeMarker(context.Context, db.InsertResumeMarkerParams) error {
	return errNoColumn
}

func (brokenMarkers) ListResumeMarkers(context.Context, string) ([]db.ResumeMarker, error) {
	return nil, errNoColumn
}

func TestAMarkerThatCantBeSavedIsHeldInMemory(t *testing.T) {
	t.Parallel()
	_, conn := newStoreConn(t)
	s := restart.NewStore(brokenMarkers{Querier: db.New(conn)})
	ctx := t.Context()
	deferred := []restart.DeferredCall{{ToolCallID: "tc1", ToolName: "task", Input: `{"prompt":"go"}`}}
	n, heldErr := s.FlushHeld(ctx)
	require.Zero(t, n)
	require.NoError(t, heldErr)

	err := s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "s1", CallID: "m0$$call", DeferredCalls: deferred, CloseLead: true})
	require.ErrorIs(t, err, restart.ErrHeld)
	require.ErrorIs(t, err, errNoColumn)
	require.Error(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-b"), SessionID: "s2"}))

	n, heldErr = s.FlushHeld(ctx)
	require.Equal(t, 2, n)
	require.ErrorIs(t, heldErr, errNoColumn)
	got, err := s.Markers(ctx, "inst-a")
	require.ErrorIs(t, err, errNoColumn, "the table still can't be read")
	require.Len(t, got, 1, "only inst-a's held marker")
	m := got[0]
	require.Negative(t, m.ID)
	require.Equal(t, "s1", m.SessionID)
	require.True(t, m.CloseLead)
	require.Equal(t, deferred, m.DeferredCalls)
	require.WithinDuration(t, time.Now(), m.CreatedAt, time.Minute)

	byCall, ok, err := s.CallMarker(ctx, "m0$$call")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, m, byCall)
	has, err := s.HasCallMarker(ctx, "m0$$call")
	require.NoError(t, err)
	require.True(t, has)
	_, ok, err = s.CallMarker(ctx, "")
	require.NoError(t, err)
	require.False(t, ok, "inst-b's held marker has no call, so it's no call's marker")
	has, err = s.HasCallMarker(ctx, "")
	require.NoError(t, err)
	require.False(t, has)
	ids, err := s.DeferredToolCallIDs(ctx, "s1")
	require.NoError(t, err)
	require.Equal(t, []string{"tc1"}, ids)

	attempts, err := s.Attempt(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, 1, attempts)
	attempts, err = s.Attempt(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	require.NoError(t, s.RefundAttempt(ctx, m.ID))
	got, _ = s.Markers(ctx, "inst-a")
	require.Equal(t, 1, got[0].Attempts)
	require.NoError(t, s.RefundAttempt(ctx, m.ID))
	require.NoError(t, s.RefundAttempt(ctx, m.ID))
	got, _ = s.Markers(ctx, "inst-a")
	require.Zero(t, got[0].Attempts, "a refund never goes below zero")

	require.NoError(t, s.DeleteMarker(ctx, m.ID))
	got, _ = s.Markers(ctx, "inst-a")
	require.Empty(t, got)
	n, heldErr = s.FlushHeld(ctx)
	require.Equal(t, 1, n)
	require.ErrorIs(t, heldErr, errNoColumn, "inst-b's marker is still held")
	others, _ := s.Markers(ctx, "inst-b")
	require.NoError(t, s.DeleteMarker(ctx, others[0].ID))
	n, heldErr = s.FlushHeld(ctx)
	require.Zero(t, n)
	require.NoError(t, heldErr, "nothing held, nothing to report")
}

func TestHeldMarkersFollowThoseInTheTable(t *testing.T) {
	t.Parallel()
	s, conn := newStoreConn(t)
	ctx := t.Context()
	require.NoError(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "saved"}))
	broken := restart.NewStore(failingInsert{Querier: db.New(conn)})
	require.Error(t, broken.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "held"}))

	got, err := broken.Markers(ctx, "inst-a")

	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, "saved", got[0].SessionID)
	require.Positive(t, got[0].ID)
	require.Equal(t, "held", got[1].SessionID)
	require.Equal(t, int64(-1), got[1].ID)
}

type failingInsert struct {
	db.Querier
}

func (failingInsert) InsertResumeMarker(context.Context, db.InsertResumeMarkerParams) error {
	return errNoColumn
}

func TestFollowUpsRoundTripPerInstance(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	require.NoError(t, s.CarryFollowUps(ctx, owner("inst-a"), []restart.FollowUps{
		{SessionID: "child-1", Texts: []string{"also do X", "and Y"}},
		{SessionID: "child-2", Texts: []string{"stop"}},
	}))
	require.NoError(t, s.CarryFollowUps(ctx, owner("inst-b"), []restart.FollowUps{{SessionID: "child-3", Texts: []string{"other"}}}))

	got, err := s.TakeFollowUps(ctx, "inst-a", func(sessionID string) bool { return sessionID == "child-1" })
	require.NoError(t, err)
	require.Equal(t, []restart.FollowUps{{SessionID: "child-1", Texts: []string{"also do X", "and Y"}}}, got)
	rest, err := s.TakeFollowUps(ctx, "inst-a", func(string) bool { return true })
	require.NoError(t, err)
	require.Equal(t, []restart.FollowUps{{SessionID: "child-2", Texts: []string{"stop"}}}, rest)
	none, err := s.TakeFollowUps(ctx, "inst-a", func(string) bool { return true })
	require.NoError(t, err)
	require.Empty(t, none)
}

func TestTheNewestHeldMarkerOfACallWins(t *testing.T) {
	t.Parallel()
	_, conn := newStoreConn(t)
	s := restart.NewStore(brokenMarkers{Querier: db.New(conn)})
	ctx := t.Context()
	require.Error(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "child", CallID: "m0$$call", LeafMessageID: "old"}))
	require.Error(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "child", CallID: "m0$$call", LeafMessageID: "new"}))

	got, ok, err := s.CallMarker(ctx, "m0$$call")

	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "new", got.LeafMessageID)
}

func TestFlushingWritesHeldMarkersTheTableNowTakes(t *testing.T) {
	t.Parallel()
	_, conn := newStoreConn(t)
	q := &switchable{Querier: db.New(conn), broken: true}
	s := restart.NewStore(q)
	ctx := t.Context()
	require.Error(t, s.SaveMarker(ctx, restart.Marker{Owner: owner("inst-a"), SessionID: "s1", Wake: true}))
	q.broken = false

	n, err := s.FlushHeld(ctx)

	require.NoError(t, err)
	require.Zero(t, n)
	got, err := s.Markers(ctx, "inst-a")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Positive(t, got[0].ID, "the marker is a row now")
	require.True(t, got[0].Wake)
}

type switchable struct {
	db.Querier
	broken bool
}

func (q *switchable) InsertResumeMarker(ctx context.Context, arg db.InsertResumeMarkerParams) error {
	if q.broken {
		return errNoColumn
	}
	return q.Querier.InsertResumeMarker(ctx, arg)
}
