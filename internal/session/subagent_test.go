package session_test

import (
	"database/sql"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/pubsub"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func newSubagentTestService(t *testing.T) session.Service {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Release(dataDir) })
	return session.NewService(db.New(conn), conn)
}

func newChild(t *testing.T, svc session.Service, parentID, id string) session.Session {
	t.Helper()
	child, err := svc.CreateTaskSession(t.Context(), id, parentID, "child")
	require.NoError(t, err)
	return child
}

func TestCreateSubagentAssignsATypedHandle(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg-1$$call-1")

	created, err := svc.CreateSubagent(t.Context(), session.Subagent{
		SessionID:       child.ID,
		ParentSessionID: parent.ID,
		Origin:          session.SubagentOriginTask,
		AgentType:       "fixer",
		Depth:           2,
		Provider:        "anthropic",
		Model:           "claude",
	})
	require.NoError(t, err)
	require.Regexp(t, `^fixer-[0-9a-f]{4}$`, created.Handle)

	got, err := svc.GetSubagentByHandle(t.Context(), parent.ID, created.Handle)
	require.NoError(t, err)
	require.Equal(t, created, got)

	require.Equal(t, child.ID, got.SessionID)

	got, err = svc.GetSubagent(t.Context(), child.ID)
	require.NoError(t, err)
	require.Equal(t, created, got)
	_, err = svc.GetSubagent(t.Context(), parent.ID)
	require.ErrorIs(t, err, sql.ErrNoRows, "a top-level session isn't a subagent")
}

func TestCreateSubagentLengthensACollidingHandle(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)

	// Find two child IDs whose handles share the first four hash digits.
	first, second := collidingChildIDs(t)
	handles := make([]string, 0, 2)
	for _, id := range []string{first, second} {
		child := newChild(t, svc, parent.ID, id)
		created, err := svc.CreateSubagent(t.Context(), session.Subagent{
			SessionID: child.ID, ParentSessionID: parent.ID, Origin: session.SubagentOriginTask,
			AgentType: "explorer", Provider: "p", Model: "m",
		})
		require.NoError(t, err)
		handles = append(handles, created.Handle)
	}
	require.Len(t, handles[0], len("explorer-")+4)
	require.Len(t, handles[1], len("explorer-")+5)
	require.True(t, strings.HasPrefix(handles[1], handles[0]))
}

func collidingChildIDs(t *testing.T) (string, string) {
	t.Helper()
	seen := map[string]string{}
	for i := range 100000 {
		id := "msg$$call-" + strconv.Itoa(i)
		prefix := session.HashID(id)[:4]
		if other, ok := seen[prefix]; ok && session.HashID(other)[:5] != session.HashID(id)[:5] {
			return other, id
		}
		seen[prefix] = id
	}
	t.Fatal("no colliding IDs found")
	return "", ""
}

func TestGetSubagentByHandleOnlyFindsDirectChildren(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	other, err := svc.Create(t.Context(), "other", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg$$call")
	created, err := svc.CreateSubagent(t.Context(), session.Subagent{
		SessionID: child.ID, ParentSessionID: parent.ID, Origin: session.SubagentOriginTask,
		AgentType: "fixer", Provider: "p", Model: "m",
	})
	require.NoError(t, err)

	_, err = svc.GetSubagentByHandle(t.Context(), other.ID, created.Handle)
	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestSubagentCallLinksACallToItsChildSession(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg-1$$call-1")

	call := session.SubagentCall{ID: "msg-2$$call-9", SessionID: child.ID, Kind: session.SubagentCallResume}
	require.NoError(t, svc.CreateSubagentCall(t.Context(), call))

	got, err := svc.GetSubagentCall(t.Context(), call.ID)
	require.NoError(t, err)
	require.Equal(t, call.ID, got.ID)
	require.Equal(t, call.SessionID, got.SessionID)
	require.Equal(t, call.Kind, got.Kind)
}

func TestRollUpChildCostAddsOnlyNewCost(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg$$call")

	setCost(t, svc, child.ID, 0.25)
	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, ""))
	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, ""))
	requireCost(t, svc, parent.ID, 0.25)

	setCost(t, svc, child.ID, 0.40)
	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, ""))
	requireCost(t, svc, parent.ID, 0.40)
}

func TestRollUpChildCostFromSiblingsAtOnceLosesNothing(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)

	const siblings = 8
	ids := make([]string, siblings)
	for i := range siblings {
		ids[i] = newChild(t, svc, parent.ID, "msg$$call-"+strconv.Itoa(i)).ID
		setCost(t, svc, ids[i], 0.1)
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { require.NoError(t, svc.RollUpChildCost(t.Context(), id, "")) })
	}
	wg.Wait()
	requireCost(t, svc, parent.ID, 0.8)
}

func setCost(t *testing.T, svc session.Service, id string, cost float64) {
	t.Helper()
	s, err := svc.Get(t.Context(), id)
	require.NoError(t, err)
	require.NoError(t, svc.AddCost(t.Context(), id, cost-s.Cost))
}

func requireCost(t *testing.T, svc session.Service, id string, want float64) {
	t.Helper()
	s, err := svc.Get(t.Context(), id)
	require.NoError(t, err)
	require.InDelta(t, want, s.Cost, 1e-9)
}

func TestRollUpChildCostFailsWhenTheParentIsGone(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg$$call")
	setCost(t, svc, child.ID, 0.25)
	require.NoError(t, svc.Delete(t.Context(), parent.ID))

	require.ErrorContains(t, svc.RollUpChildCost(t.Context(), child.ID, ""), "parent session")
}

func TestStaleParentSaveKeepsRolledUpCost(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg$$call")

	stale, err := svc.Get(t.Context(), parent.ID)
	require.NoError(t, err)
	setCost(t, svc, child.ID, 0.30)
	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, ""))

	// A save from a copy read before the rollup, such as a todos update,
	// never touches cost, so it can't undo the rollup.
	stale.Todos = []session.Todo{{Content: "x", Status: session.TodoStatusPending}}
	stale.Cost = 0
	_, err = svc.Save(t.Context(), stale)
	require.NoError(t, err)
	requireCost(t, svc, parent.ID, 0.30)
}

func TestRollUpChildCostAlsoChargesTheCall(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "m1$$c1")
	require.NoError(t, svc.CreateSubagentCall(t.Context(), session.SubagentCall{ID: "m1$$c1", SessionID: child.ID, Kind: session.SubagentCallNew}))
	require.NoError(t, svc.CreateSubagentCall(t.Context(), session.SubagentCall{ID: "m2$$c2", SessionID: child.ID, Kind: session.SubagentCallResume}))

	setCost(t, svc, child.ID, 0.25)
	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, "m1$$c1"))
	setCost(t, svc, child.ID, 0.40)
	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, "m2$$c2"))
	require.NoError(t, svc.FinishSubagentCall(t.Context(), "m2$$c2"))

	first, err := svc.GetSubagentCall(t.Context(), "m1$$c1")
	require.NoError(t, err)
	second, err := svc.GetSubagentCall(t.Context(), "m2$$c2")
	require.NoError(t, err)
	require.InDelta(t, 0.25, first.Cost, 1e-9)
	require.InDelta(t, 0.15, second.Cost, 1e-9)
	require.Zero(t, first.FinishedAt)
	require.NotZero(t, second.FinishedAt)
	require.NotZero(t, second.CreatedAt)
	requireCost(t, svc, parent.ID, 0.40)
}

func TestCostNeverShrinks(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	require.NoError(t, svc.AddCost(t.Context(), parent.ID, 0.5))

	require.ErrorContains(t, svc.AddCost(t.Context(), parent.ID, -0.1), "cost can't change")
	require.ErrorContains(t, svc.AddCost(t.Context(), parent.ID, math.NaN()), "cost can't change")
	requireCost(t, svc, parent.ID, 0.5)
}

func TestCostRejectsInfiniteDeltas(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	require.ErrorContains(t, svc.AddCost(t.Context(), parent.ID, math.Inf(1)), "cost can't")
	require.Error(t, svc.UpdateTitleAndUsage(t.Context(), parent.ID, "t", false, 0, 0, -1))
	requireCost(t, svc, parent.ID, 0)
}

func TestRollUpWithNothingNewWritesNothing(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg$$call")
	before, err := svc.Get(t.Context(), parent.ID)
	require.NoError(t, err)

	events := svc.Subscribe(t.Context())
	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, ""))
	select {
	case ev := <-events:
		t.Fatalf("published %v for a rollup with nothing new", ev.Type)
	case <-time.After(50 * time.Millisecond):
	}
	after, err := svc.Get(t.Context(), parent.ID)
	require.NoError(t, err)
	require.Equal(t, before.UpdatedAt, after.UpdatedAt)
}

func nextUpdate(t *testing.T, events <-chan pubsub.Event[session.Session], id string) session.Session {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if ev.Type == pubsub.UpdatedEvent && ev.Payload.ID == id {
				return ev.Payload
			}
		case <-timeout:
			t.Fatalf("no update published for %s", id)
		}
	}
}

func TestAddCostPublishesTheNewCost(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	events := svc.Subscribe(t.Context())

	require.NoError(t, svc.AddCost(t.Context(), parent.ID, 0.2))
	require.InDelta(t, 0.2, nextUpdate(t, events, parent.ID).Cost, 1e-9)
}

func TestRollUpPublishesTheParentsNewCost(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "msg$$call")
	setCost(t, svc, child.ID, 0.3)
	events := svc.Subscribe(t.Context())

	require.NoError(t, svc.RollUpChildCost(t.Context(), child.ID, ""))
	require.InDelta(t, 0.3, nextUpdate(t, events, parent.ID).Cost, 1e-9)
}

func TestCreateSubagentTakesAFreePreferredHandle(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	other, err := svc.Create(t.Context(), "other parent", "/tmp")
	require.NoError(t, err)
	create := func(parentID, id string) string {
		t.Helper()
		child := newChild(t, svc, parentID, id)
		created, err := svc.CreateSubagent(t.Context(), session.Subagent{
			SessionID: child.ID, ParentSessionID: parentID, Origin: session.SubagentOriginTask,
			AgentType: "lead", Handle: "herdr-env-leak", Provider: "p", Model: "m",
		})
		require.NoError(t, err)
		got, err := svc.GetSubagentByHandle(t.Context(), parentID, created.Handle)
		require.NoError(t, err)
		require.Equal(t, child.ID, got.SessionID)
		return created.Handle
	}

	require.Equal(t, "herdr-env-leak", create(parent.ID, "msg$$call-1"))
	require.Regexp(t, `^herdr-env-leak-[0-9a-f]{4}$`, create(parent.ID, "msg$$call-2"))
	require.Equal(t, "herdr-env-leak", create(other.ID, "msg$$call-3"), "another parent's handles don't collide")
}

func TestListSubagentCallResultsReturnsASessionsEndedCallsOldestFirst(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Release(dataDir) })
	svc := session.NewService(db.New(conn), conn)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "m1$$c1")
	other := newChild(t, svc, parent.ID, "m9$$c9")
	calls := []struct {
		id, sessionID, result string
		createdAt             int64
	}{
		{id: "m1$$c1", sessionID: child.ID, result: "later, first in", createdAt: 200},
		{id: "m2$$c2", sessionID: child.ID, result: "earliest", createdAt: 100},
		{id: "m3$$c3", sessionID: child.ID, createdAt: 50},
		{id: "m4$$c4", sessionID: child.ID, result: "later, second in", createdAt: 200},
		{id: "m9$$c9", sessionID: other.ID, result: "another session's", createdAt: 10},
	}
	for _, c := range calls {
		require.NoError(t, svc.CreateSubagentCall(t.Context(), session.SubagentCall{
			ID: c.id, SessionID: c.sessionID, Kind: session.SubagentCallNew, Background: true, State: session.SubagentCallRunning, InstanceID: "i1",
		}))
		if c.result != "" {
			_, err := svc.EndBackgroundSubagentCall(t.Context(), c.id, "i1", session.SubagentCallCompleted, c.result)
			require.NoError(t, err)
		}
		_, err := conn.ExecContext(t.Context(), "UPDATE subagent_calls SET created_at = ? WHERE id = ?", c.createdAt, c.id)
		require.NoError(t, err)
	}

	got, err := svc.ListSubagentCallResults(t.Context(), child.ID)

	require.NoError(t, err)
	require.Equal(t, []string{"earliest", "later, first in", "later, second in"}, got)
}

func TestListSubagentCallsReturnsASessionsCallsOldestFirst(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Release(dataDir) })
	svc := session.NewService(db.New(conn), conn)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "m1$$c1")
	other := newChild(t, svc, parent.ID, "m9$$c9")
	calls := []struct {
		id, sessionID string
		kind          session.SubagentCallKind
		createdAt     int64
		finished      bool
	}{
		{id: "m1$$c1", sessionID: child.ID, kind: session.SubagentCallNew, createdAt: 200, finished: true},
		{id: "m2$$c2", sessionID: child.ID, kind: session.SubagentCallResume, createdAt: 300},
		{id: "m3$$c3", sessionID: child.ID, kind: session.SubagentCallResume, createdAt: 200},
		{id: "m9$$c9", sessionID: other.ID, kind: session.SubagentCallNew, createdAt: 10},
	}
	for _, c := range calls {
		require.NoError(t, svc.CreateSubagentCall(t.Context(), session.SubagentCall{
			ID: c.id, SessionID: c.sessionID, Kind: c.kind, Background: true, State: session.SubagentCallRunning, InstanceID: "i1",
		}))
		_, err := conn.ExecContext(t.Context(), "UPDATE subagent_calls SET created_at = ?, cost = 0.5 WHERE id = ?", c.createdAt, c.id)
		require.NoError(t, err)
		if c.finished {
			_, err := conn.ExecContext(t.Context(), "UPDATE subagent_calls SET state = 'completed', finished_at = 250 WHERE id = ?", c.id)
			require.NoError(t, err)
		}
	}

	got, err := svc.ListSubagentCalls(t.Context(), child.ID)

	require.NoError(t, err)
	require.Len(t, got, 3)
	require.Equal(t, []string{"m1$$c1", "m3$$c3", "m2$$c2"}, []string{got[0].ID, got[1].ID, got[2].ID})
	first := got[0]
	require.Equal(t, child.ID, first.SessionID)
	require.Equal(t, session.SubagentCallNew, first.Kind)
	require.Equal(t, session.SubagentCallCompleted, first.State)
	require.Equal(t, int64(200), first.CreatedAt)
	require.Equal(t, int64(250), first.FinishedAt)
	require.InDelta(t, 0.5, first.Cost, 1e-9)
	require.Equal(t, session.SubagentCallResume, got[2].Kind)
	require.Equal(t, session.SubagentCallRunning, got[2].State)
	require.Zero(t, got[2].FinishedAt)
}

func TestListSubagentCallsByIDReturnsOnlyTheStoredCallsAsked(t *testing.T) {
	t.Parallel()
	svc := newSubagentTestService(t)
	parent, err := svc.Create(t.Context(), "parent", "/tmp")
	require.NoError(t, err)
	child := newChild(t, svc, parent.ID, "m1$$c1")
	for _, id := range []string{"m1$$c1", "m2$$c2", "m3$$c3"} {
		require.NoError(t, svc.CreateSubagentCall(t.Context(), session.SubagentCall{ID: id, SessionID: child.ID, Kind: session.SubagentCallNew}))
	}

	got, err := svc.ListSubagentCallsByID(t.Context(), []string{"m3$$c3", "m1$$c1", "m9$$none"})

	require.NoError(t, err)
	var gotIDs []string
	for _, call := range got {
		require.Equal(t, child.ID, call.SessionID)
		gotIDs = append(gotIDs, call.ID)
	}
	require.ElementsMatch(t, []string{"m1$$c1", "m3$$c3"}, gotIDs)
}
