package jobevents

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func callIDs(results []ChildResult) []string {
	ids := make([]string, 0, len(results))
	for _, r := range results {
		ids = append(ids, r.CallID)
	}
	return ids
}

func TestChildResultsAreClaimedAheadOfJobEvents(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.JobCompleted(info("001", "parent"), "")
	require.True(t, s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent", Text: "done", Wake: WakeCapped}))

	results, events, remaining := s.ClaimNotices("parent", 1, nil)
	require.Equal(t, []string{"call-1"}, callIDs(results))
	require.Empty(t, events)
	require.Equal(t, 1, remaining)
}

func TestClaimNoticesFillsTheRestWithJobEvents(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.JobCompleted(info("001", "parent"), "")
	s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent", Text: "done"})
	s.AddChildResult(ChildResult{CallID: "call-2", SessionID: "other", Text: "done"})

	results, events, remaining := s.ClaimNotices("parent", 5, nil)
	require.Equal(t, []string{"call-1"}, callIDs(results))
	require.Equal(t, []string{"001"}, jobIDsOf(events))
	require.Zero(t, remaining)
}

func TestAddChildResultRejectsACallAlreadyQueued(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	require.True(t, s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent"}))
	require.False(t, s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent"}))
	require.True(t, s.HasChildResult("call-1"))
}

func TestAReservedResultHoldsItsParentsNotices(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.ReserveChildResult("call-1", "parent")
	s.JobCompleted(info("001", "parent"), "")

	results, events, _ := s.ClaimNotices("parent", 5, nil)
	require.Empty(t, results)
	require.Empty(t, events, "a handed job's notice can't arrive before the result that introduces it")

	s.CompleteChildResult(ChildResult{CallID: "call-1", Text: "done", Wake: WakeCapped})
	results, events, _ = s.ClaimNotices("parent", 5, nil)
	require.Equal(t, []string{"call-1"}, callIDs(results))
	require.Equal(t, "done", results[0].Text)
	require.Equal(t, []string{"001"}, jobIDsOf(events))
}

func TestDroppedReservationReleasesTheHold(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.ReserveChildResult("call-1", "parent")
	s.JobCompleted(info("001", "parent"), "")
	s.DropChildResult("call-1")

	results, events, _ := s.ClaimNotices("parent", 5, nil)
	require.Empty(t, results)
	require.Equal(t, []string{"001"}, jobIDsOf(events))
}

func TestReleasedChildResultsAreClaimableAgain(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent"})
	results, _, _ := s.ClaimNotices("parent", 5, nil)
	require.Len(t, results, 1)
	again, _, _ := s.ClaimNotices("parent", 5, nil)
	require.Empty(t, again, "a claimed result isn't claimed twice")

	s.ReleaseChildResults([]string{"call-1"})
	again, _, _ = s.ClaimNotices("parent", 5, nil)
	require.Len(t, again, 1)

	s.SettleChildResults([]string{"call-1"})
	require.False(t, s.HasChildResult("call-1"))
}

func TestOnlyWakingResultsCountForAWake(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent", Wake: WakeNever})
	require.False(t, s.HasWakingResult("parent", nil))
	require.False(t, s.HasPending("parent", nil), "child results aren't shell job events")

	s.AddChildResult(ChildResult{CallID: "call-2", SessionID: "parent", Wake: WakeCapped})
	require.True(t, s.HasWakingResult("parent", nil))
	s.ClaimNotices("parent", 5, nil)
	require.False(t, s.HasWakingResult("parent", nil), "a claimed result is no longer pending")
}

func TestOnlyFreeResultsCountForAFreeWake(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "capped", SessionID: "parent", Wake: WakeCapped})
	s.AddChildResult(ChildResult{CallID: "other", SessionID: "elsewhere", Wake: WakeFree})
	require.False(t, s.HasFreeWakingResult("parent", nil))

	s.AddChildResult(ChildResult{CallID: "free", SessionID: "parent", Wake: WakeFree})
	require.True(t, s.HasFreeWakingResult("parent", nil))
	require.True(t, s.HasWakingResult("parent", nil), "a free result also wakes")

	s.ReserveChildResult("held", "parent")
	require.False(t, s.HasFreeWakingResult("parent", nil), "a wake now would deliver nothing")
	s.DropChildResult("held")

	s.ClaimNotices("parent", 5, nil)
	require.False(t, s.HasFreeWakingResult("parent", nil), "a claimed result is no longer pending")
}

func TestCompletingAResultSignalsPending(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.ReserveChildResult("call-1", "parent")
	select {
	case <-s.Pending():
		t.Fatal("a reservation isn't pending")
	default:
	}
	s.CompleteChildResult(ChildResult{CallID: "call-1", Text: "done", Wake: WakeCapped})
	select {
	case <-s.Pending():
	default:
		t.Fatal("a completed result signals")
	}
}

func TestAReservedSiblingHoldsBackTheWake(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "a", SessionID: "parent", Text: "done", Wake: WakeCapped})
	s.ReserveChildResult("b", "parent")
	require.False(t, s.HasWakingResult("parent", nil), "a wake now would deliver nothing")

	s.CompleteChildResult(ChildResult{CallID: "b", Text: "done", Wake: WakeNever})
	require.True(t, s.HasWakingResult("parent", nil))
}

func TestHoldingIsPerSession(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.ReserveChildResult("other", "elsewhere")
	require.False(t, s.Holding("parent"))

	s.AddChildResult(ChildResult{CallID: "ready", SessionID: "parent"})
	require.False(t, s.Holding("parent"), "a ready result holds nothing back")

	s.ReserveChildResult("held", "parent")
	require.True(t, s.Holding("parent"))
}

func TestHasWakingResultIgnoresOtherSessions(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "other", SessionID: "elsewhere"})
	s.AddChildResult(ChildResult{CallID: "mine", SessionID: "parent", Wake: WakeCapped})
	require.True(t, s.HasWakingResult("parent", nil))
}

func TestClaimNoticesCountsWhatItLeaves(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "elsewhere", SessionID: "other"})
	for _, id := range []string{"a", "b", "c", "d"} {
		s.AddChildResult(ChildResult{CallID: id, SessionID: "parent"})
	}

	results, _, remaining := s.ClaimNotices("parent", 2, nil)
	require.Equal(t, []string{"a", "b"}, callIDs(results), "another session's result doesn't stop the claim")
	require.Equal(t, 2, remaining)

	results, _, remaining = s.ClaimNotices("parent", 2, nil)
	require.Equal(t, []string{"c", "d"}, callIDs(results), "claimed results are skipped")
	require.Zero(t, remaining)
}

func TestWakingResultsListsWhatAWakeWouldDeliver(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "a", SessionID: "chief", Source: "lead-a", Wake: WakeFree})
	s.AddChildResult(ChildResult{CallID: "q1", SessionID: "chief", Kind: ResultQuestion, QuestionID: 1, Source: "lead-b", Wake: WakeFree})
	s.AddChildResult(ChildResult{CallID: "quiet", SessionID: "chief", Source: "lead-c"})
	s.AddChildResult(ChildResult{CallID: "other", SessionID: "elsewhere", Source: "lead-d", Wake: WakeFree})
	s.AddChildResult(ChildResult{CallID: "capped", SessionID: "chief", Source: "lead-e", Wake: WakeCapped})

	waking := s.WakingResults("chief", nil)
	require.Equal(t, []string{"a", "q1", "capped"}, callIDs(waking))

	s.ClaimNotices("chief", 1, nil)
	require.Equal(t, []string{"q1", "capped"}, callIDs(s.WakingResults("chief", nil)), "a claimed result is no longer pending")

	s.ReserveChildResult("held", "chief")
	require.Empty(t, s.WakingResults("chief", nil), "a reservation holds every notice back")
}

func TestCompleteChildResultRecordsWhatItReports(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.ReserveChildResult("a", "chief")
	s.CompleteChildResult(ChildResult{CallID: "a", Source: "lead-a", Text: "done", Wake: WakeFree, Unsteered: true})
	s.ReserveChildResult("b", "chief")
	s.CompleteChildResult(ChildResult{CallID: "b", Source: "lead-b", Text: "closed", Aside: true})

	results, _, _ := s.ClaimNotices("chief", 5, nil)
	require.Len(t, results, 2)
	require.Equal(t, []string{"lead-a", "lead-b"}, []string{results[0].Source, results[1].Source})
	require.Equal(t, []string{"done", "closed"}, []string{results[0].Text, results[1].Text})
	require.Equal(t, []Wake{WakeFree, WakeNever}, []Wake{results[0].Wake, results[1].Wake})
	require.Equal(t, []bool{false, true}, []bool{results[0].Aside, results[1].Aside})
	require.Equal(t, []bool{true, false}, []bool{results[0].Unsteered, results[1].Unsteered})
}
