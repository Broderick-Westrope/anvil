package jobevents

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// only delivers the sources listed.
func only(ids ...string) Deliverable {
	return func(id string) bool { return slices.Contains(ids, id) }
}

func TestAHeldResultIsNotClaimedOrCounted(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent", "002": "parent"})
	s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent", Text: "here"})
	s.AddChildResult(ChildResult{CallID: "call-2", SessionID: "parent", Text: "elsewhere"})
	s.JobCompleted(info("001", "parent"), "")
	s.JobCompleted(info("002", "parent"), "")

	results, events, remaining := s.ClaimNotices("parent", 1, only("call-1", "001"))
	require.Equal(t, []string{"call-1"}, callIDs(results))
	require.Empty(t, events)
	require.Equal(t, 1, remaining, "only the deliverable job event is left to count")

	results, events, remaining = s.ClaimNotices("parent", 5, only("call-1", "001"))
	require.Empty(t, results)
	require.Equal(t, []string{"001"}, jobIDsOf(events))
	require.Zero(t, remaining)
}

func TestAHeldResultDoesNotWake(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, nil)
	s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent", Text: "elsewhere", Wake: WakeFree})

	require.False(t, s.HasWakingResult("parent", only()))
	require.False(t, s.HasFreeWakingResult("parent", only()))
	require.True(t, s.HasFreeWakingResult("parent", only("call-1")))
}

func TestAHeldJobEventIsNotPending(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.JobCompleted(info("001", "parent"), "")

	require.False(t, s.HasPending("parent", only()))
	require.True(t, s.HasPending("parent", only("001")))
}

func TestAWatchMatchIsNeverHeld(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.PatternMatched(info("001", "parent"), 1, "ready")

	_, events, _ := s.ClaimNotices("parent", 5, only())
	require.Len(t, events, 1, "only a watch makes a match, and it promised whichever branch set it")
}

func TestNilDeliversEverything(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.AddChildResult(ChildResult{CallID: "call-1", SessionID: "parent", Text: "done", Wake: WakeCapped})
	s.JobCompleted(info("001", "parent"), "")

	require.True(t, s.HasWakingResult("parent", nil))
	require.True(t, s.HasPending("parent", nil))
	results, events, _ := s.ClaimNotices("parent", 5, nil)
	require.Len(t, results, 1)
	require.Len(t, events, 1)
}

func TestClaimCarriedTakesEveryMatchingNoticePastAReservation(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent", "002": "parent"})
	s.ReserveChildResult("call-0", "parent")
	for _, id := range []string{"call-1", "call-2", "call-3", "call-4", "call-5", "call-6"} {
		s.AddChildResult(ChildResult{CallID: id, SessionID: "parent", Text: id})
	}
	s.AddChildResult(ChildResult{CallID: "call-7", SessionID: "parent", Text: "elsewhere"})
	s.JobCompleted(info("001", "parent"), "")
	s.JobCompleted(info("002", "parent"), "")

	results, events := s.ClaimCarried("parent", only("call-0", "call-1", "call-2", "call-3", "call-4", "call-5", "call-6", "001"))
	require.Equal(t, []string{"call-1", "call-2", "call-3", "call-4", "call-5", "call-6"}, callIDs(results))
	require.Equal(t, []string{"001"}, jobIDsOf(events))

	results, events, _ = s.ClaimNotices("parent", 10, nil)
	require.Empty(t, results, "the reservation still holds the rest")
	require.Empty(t, events)
}

func TestHasNoticesSeesAReadyResultOrAPendingEvent(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	require.False(t, s.HasNotices("parent"))

	s.ReserveChildResult("call-1", "parent")
	require.False(t, s.HasNotices("parent"), "a reserved result has nothing to deliver yet")
	s.CompleteChildResult(ChildResult{CallID: "call-1", Text: "done", Wake: WakeNever})
	require.True(t, s.HasNotices("parent"))
	s.SettleChildResults([]string{"call-1"})

	s.JobCompleted(info("001", "parent"), "")
	require.True(t, s.HasNotices("parent"))
	require.False(t, s.HasNotices("other"))
}

func TestClaimCarriedLeavesAWatchMatchItDoesNotTake(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.PatternMatched(info("001", "parent"), 1, "ready")

	_, events := s.ClaimCarried("parent", only())
	require.Empty(t, events)

	_, events, _ = s.ClaimNotices("parent", 5, nil)
	require.Len(t, events, 1, "a match with no recorded start still reaches the current branch")
}

func TestAWatchedJobIsNeverHeld(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.WatchReplaced("001", 1)
	s.PatternMatched(info("001", "parent"), 1, "ready")
	s.JobCompleted(info("001", "parent"), "")

	require.True(t, s.HasPending("parent", only()), "a watch promised whichever branch set it a notice")
	_, events, _ := s.ClaimNotices("parent", 5, only())
	require.Len(t, events, 2)
}

func TestClaimCarriedTakesOnlyWhatItAllowsEvenWhenWatched(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.WatchReplaced("001", 1)
	s.JobCompleted(info("001", "parent"), "")

	_, events := s.ClaimCarried("parent", only())
	require.Empty(t, events, "a carried notice says this branch started the job")
}

func TestClaimCarriedLeavesAWatchMatchOfAJobItCarries(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent"})
	s.WatchReplaced("001", 1)
	s.PatternMatched(info("001", "parent"), 1, "ready")
	s.JobCompleted(info("001", "parent"), "")

	_, events := s.ClaimCarried("parent", only("001"))
	require.Len(t, events, 1)
	require.Equal(t, KindCompleted, events[0].Kind, "a match is live progress, delivered as usual")
}

func TestAHeldCompletionAheadOfADeliverableOneIsSkippedNotStoppedAt(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t, map[string]string{"001": "parent", "002": "parent"})
	s.JobCompleted(info("001", "parent"), "")
	s.JobCompleted(info("002", "parent"), "")

	_, events, _ := s.ClaimNotices("parent", 5, only("002"))
	require.Equal(t, []string{"002"}, jobIDsOf(events))
}
