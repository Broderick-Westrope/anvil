package apiserver

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

// leadReads records which lead lists were read.
type leadReads struct {
	session.Service
	mu sync.Mutex
	// closed counts reads of every closed lead, in counts those of named
	// leads.
	closed int
	in     [][]string
}

func (r *leadReads) ChiefLeads(ctx context.Context, chiefID string, includeClosed bool) ([]session.ChiefLead, error) {
	if includeClosed {
		r.mu.Lock()
		r.closed++
		r.mu.Unlock()
	}
	return r.Service.ChiefLeads(ctx, chiefID, includeClosed)
}

func (r *leadReads) ChiefLeadsClosedSince(ctx context.Context, chiefID string, closedSince int64) ([]session.ChiefLead, error) {
	r.mu.Lock()
	r.closed++
	r.mu.Unlock()
	return r.Service.ChiefLeadsClosedSince(ctx, chiefID, closedSince)
}

func (r *leadReads) ChiefLeadsIn(ctx context.Context, chiefID string, ids []string) ([]session.ChiefLead, error) {
	r.mu.Lock()
	r.in = append(r.in, ids)
	r.mu.Unlock()
	return r.Service.ChiefLeadsIn(ctx, chiefID, ids)
}

func TestMarkingAClosedLeadViewedReadsOnlyThatLead(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	var leads []string
	for _, id := range []string{"msg-1$$call-1", "msg-2$$call-2"} {
		lead, err := f.Sessions.CreateTaskSession(f.Context, id, chief.ID, "Fix the leak")
		require.NoError(t, err)
		_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
			SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
		}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
		require.NoError(t, err)
		_, err = f.Conn.ExecContext(f.Context, "UPDATE leads SET closed_at = ? WHERE session_id = ?", time.Now().UnixMilli(), lead.ID)
		require.NoError(t, err)
		leads = append(leads, lead.ID)
	}
	reads := &leadReads{Service: f.Sessions}
	f.Workspace.App().Sessions = reads
	s := New(f.Context, f.Workspace, "test-build")

	_, err = s.leadMarkViewed(t.Context(), nil, sessionRef{SessionID: leads[1]})
	require.NoError(t, err)

	reads.mu.Lock()
	defer reads.mu.Unlock()
	require.Zero(t, reads.closed, "no read of every closed lead")
	require.Equal(t, [][]string{{leads[1]}}, reads.in)
}
