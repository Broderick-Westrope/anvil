package session_test

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/jobstore"
	"github.com/stretchr/testify/require"
)

func (f backgroundFixture) job(t *testing.T, sessionID string) string {
	t.Helper()
	key, err := db.New(f.conn).CreateBackgroundJob(t.Context(), db.CreateBackgroundJobParams{
		SessionID: sessionID, Origin: "explicit", Command: "true", WorkingDir: "/tmp", StartedAt: 1, InstanceID: "inst",
	})
	require.NoError(t, err)
	return jobstore.FormatID(key)
}

func TestPendingStartsListsTheStartsOfAParentsBackgroundCallsAndJobs(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	jobID := f.job(t, f.parent.ID)

	require.NoError(t, f.svc.SetSubagentCallStart(t.Context(), f.parent.ID, f.call.ID, "tool-msg-1"))
	require.NoError(t, f.svc.SetBackgroundJobStart(t.Context(), f.parent.ID, jobID, "tool-msg-2"))

	starts, err := f.svc.PendingStarts(t.Context(), f.parent.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{f.call.ID: "tool-msg-1", jobID: "tool-msg-2"}, starts)
}

func TestPendingStartsLeavesOutANotifiedCall(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	require.NoError(t, f.svc.SetSubagentCallStart(t.Context(), f.parent.ID, f.call.ID, "tool-msg-1"))
	_, err := f.svc.EndBackgroundSubagentCall(t.Context(), f.call.ID, "inst-a", "completed", "done")
	require.NoError(t, err)
	require.Equal(t, []string{f.call.ID}, f.claim(t, f.call.ID))

	starts, err := f.svc.PendingStarts(t.Context(), f.parent.ID)
	require.NoError(t, err)
	require.Empty(t, starts)
}

func TestAJobStartIsRecordedOnlyByTheSessionThatOwnsIt(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	other, err := f.svc.Create(t.Context(), "other", "/tmp")
	require.NoError(t, err)
	jobID := f.job(t, other.ID)

	require.NoError(t, f.svc.SetBackgroundJobStart(t.Context(), f.parent.ID, jobID, "tool-msg-1"))

	for _, id := range []string{f.parent.ID, other.ID} {
		starts, err := f.svc.PendingStarts(t.Context(), id)
		require.NoError(t, err)
		require.Empty(t, starts)
	}
}

func TestAHandedOverJobLosesItsStart(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	child, err := f.svc.Create(t.Context(), "child", "/tmp")
	require.NoError(t, err)
	jobID := f.job(t, child.ID)
	require.NoError(t, f.svc.SetBackgroundJobStart(t.Context(), child.ID, jobID, "child-tool-msg"))
	key, ok := jobstore.ParseID(jobID)
	require.True(t, ok)

	require.NoError(t, db.New(f.conn).TransferBackgroundJobs(t.Context(), db.TransferBackgroundJobsParams{SessionID: f.parent.ID, Ids: []int64{key}}))

	starts, err := f.svc.PendingStarts(t.Context(), f.parent.ID)
	require.NoError(t, err)
	require.Empty(t, starts)
}

func TestAJobIDThatIsNotStoredRecordsNoStart(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	require.NoError(t, f.svc.SetBackgroundJobStart(t.Context(), f.parent.ID, "fallback-1", "tool-msg-1"))
	starts, err := f.svc.PendingStarts(t.Context(), f.parent.ID)
	require.NoError(t, err)
	require.Empty(t, starts)
}

func TestAForegroundCallRecordsNoStart(t *testing.T) {
	t.Parallel()
	f := newBackgroundFixture(t)
	require.NoError(t, f.svc.SetSubagentCallStart(t.Context(), f.parent.ID, "msg-9$$call-9", "tool-msg-1"))
	starts, err := f.svc.PendingStarts(t.Context(), f.parent.ID)
	require.NoError(t, err)
	require.Empty(t, starts)
}
