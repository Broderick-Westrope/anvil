package session_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func newUsageTestService(t *testing.T) (session.Service, *sql.DB) {
	t.Helper()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Release(dataDir) })
	return session.NewService(db.New(conn), conn), conn
}

type step struct {
	sessionID                       string
	finished                        int64
	input, output, cacheRead, write int64
	priceIn, priceOut, priceRead    float64
	priceWrite                      float64
	flatRate, estimated             int64
}

func recordSteps(t *testing.T, conn *sql.DB, steps ...step) {
	t.Helper()
	q := db.New(conn)
	for _, s := range steps {
		require.NoError(t, q.InsertStepUsage(t.Context(), db.InsertStepUsageParams{
			ID: uuid.NewString(), SessionID: s.sessionID, Kind: "turn", Provider: "p", ProviderType: "p", Model: "m",
			RequestStartedAt: s.finished - 1, ResponseFinishedAt: s.finished,
			InputTokens: s.input, OutputTokens: s.output, CacheReadTokens: s.cacheRead, CacheWriteTokens: s.write,
			PriceInput: s.priceIn, PriceOutput: s.priceOut, PriceCacheRead: s.priceRead, PriceCacheWrite: s.priceWrite,
			FlatRate: s.flatRate, Estimated: s.estimated,
		}))
	}
}

func costs(sessionID string, cost float64) step {
	return step{sessionID: sessionID, finished: 1000, input: 1_000_000, priceIn: cost}
}

func TestUsageSummaryAttributesCostToChiefsAndLeads(t *testing.T) {
	t.Parallel()
	svc, conn := newUsageTestService(t)
	ctx := t.Context()

	oldChief, err := svc.Create(ctx, "old chief", "/tmp")
	require.NoError(t, err)
	lead := newLead(t, svc, oldChief.ID, "call-1", session.Lead{})
	sub := newChild(t, svc, lead.ID, "call-2")
	grandchild := newChild(t, svc, sub.ID, "call-3")
	helper := newChild(t, svc, oldChief.ID, "call-4")
	chief, err := svc.CreateChiefSession(ctx, "chief", "/tmp")
	require.NoError(t, err)
	unrelated, err := svc.Create(ctx, "other", "/tmp")
	require.NoError(t, err)

	recordSteps(t, conn,
		costs(oldChief.ID, 1), costs(helper.ID, 2), costs(lead.ID, 4), costs(sub.ID, 8), costs(grandchild.ID, 16),
		step{sessionID: chief.ID, finished: 1000, output: 1_000_000, priceOut: 10, cacheRead: 1_000_000, priceRead: 20, write: 1_000_000, priceWrite: 2},
		costs(unrelated.ID, 64),
		step{sessionID: lead.ID, finished: 2000, input: 1_000_000, priceIn: 128},
		step{sessionID: lead.ID, finished: 999, input: 1_000_000, priceIn: 128},
		step{sessionID: lead.ID, finished: 1000, input: 1_000_000, priceIn: 256, flatRate: 1},
		step{sessionID: lead.ID, finished: 1000, input: 1_000_000, priceIn: 512, estimated: 1},
	)

	got, err := svc.UsageSummary(ctx, 1000, 2000, "")
	require.NoError(t, err)

	want := map[string]session.ChiefUsage{
		oldChief.ID: {
			ChiefSessionID: oldChief.ID, Cost: 31, OwnCost: 3,
			Leads: []session.LeadUsage{{SessionID: lead.ID, Cost: 28}},
		},
		chief.ID: {ChiefSessionID: chief.ID, Cost: 32, OwnCost: 32},
	}
	require.Equal(t, int64(1000), got.From)
	require.Equal(t, int64(2000), got.To)
	require.Len(t, got.Chiefs, len(want))
	for i, c := range got.Chiefs {
		if i > 0 {
			require.Less(t, got.Chiefs[i-1].ChiefSessionID, c.ChiefSessionID, "ordered by chief")
		}
		w := want[c.ChiefSessionID]
		require.Equal(t, w.ChiefSessionID, c.ChiefSessionID)
		require.InDelta(t, w.Cost, c.Cost, 1e-9)
		require.InDelta(t, w.OwnCost, c.OwnCost, 1e-9)
		require.Len(t, c.Leads, len(w.Leads))
		for j := range w.Leads {
			require.Equal(t, w.Leads[j].SessionID, c.Leads[j].SessionID)
			require.InDelta(t, w.Leads[j].Cost, c.Leads[j].Cost, 1e-9)
		}
	}

	one, err := svc.UsageSummary(ctx, 1000, 2000, chief.ID)
	require.NoError(t, err)
	require.Len(t, one.Chiefs, 1)
	require.Equal(t, chief.ID, one.Chiefs[0].ChiefSessionID)
}

func TestUsageSummaryRefusesAnEmptyRange(t *testing.T) {
	t.Parallel()
	svc, _ := newUsageTestService(t)

	_, err := svc.UsageSummary(t.Context(), 2000, 2000, "")

	require.ErrorIs(t, err, session.ErrUsageRange)
}

func TestUsageSummaryNamesEachLeadClosedOrNot(t *testing.T) {
	t.Parallel()
	svc, conn := newUsageTestService(t)
	ctx := t.Context()
	chief, err := svc.CreateChiefSession(ctx, "chief", "/tmp")
	require.NoError(t, err)
	named := func(callID, handle, label string) session.Session {
		child, err := svc.CreateTaskSession(ctx, callID, chief.ID, "Fix the leak")
		require.NoError(t, err)
		_, err = svc.CreateLeadSubagent(ctx, session.Subagent{
			SessionID: child.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3, Handle: handle,
		}, session.Lead{ChiefSessionID: chief.ID, Label: label}, session.SubagentCall{ID: child.ID + "-start", SessionID: child.ID, Kind: session.SubagentCallNew})
		require.NoError(t, err)
		return child
	}
	open := named("call-1", "open-lead", "Keep going")
	closed := named("call-2", "closed-lead", "")
	closeLead(t, conn, closed.ID, time.Unix(500, 0))
	recordSteps(t, conn, costs(open.ID, 1), costs(closed.ID, 2))

	got, err := svc.UsageSummary(ctx, 1000, 2000, chief.ID)

	require.NoError(t, err)
	require.Len(t, got.Chiefs, 1)
	byID := map[string]session.LeadUsage{}
	for _, l := range got.Chiefs[0].Leads {
		byID[l.SessionID] = l
	}
	require.Equal(t, "open-lead", byID[open.ID].Handle)
	require.Equal(t, "Keep going", byID[open.ID].Label)
	require.Equal(t, "closed-lead", byID[closed.ID].Handle, "a closed lead is still named")
	require.Equal(t, "Fix the leak", byID[closed.ID].Label, "a lead with no label is named by its session's title")
}

func TestUsageSummaryRollsAClosedLeadsSessionsIntoItsRow(t *testing.T) {
	t.Parallel()
	svc, conn := newUsageTestService(t)
	ctx := t.Context()
	chief, err := svc.CreateChiefSession(ctx, "chief", "/tmp")
	require.NoError(t, err)
	lead := func(callID, handle, label string) session.Session {
		child, err := svc.CreateTaskSession(ctx, callID, chief.ID, "Fix the leak")
		require.NoError(t, err)
		_, err = svc.CreateLeadSubagent(ctx, session.Subagent{
			SessionID: child.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3, Handle: handle,
		}, session.Lead{ChiefSessionID: chief.ID, Label: label}, session.SubagentCall{ID: child.ID + "-start", SessionID: child.ID, Kind: session.SubagentCallNew})
		require.NoError(t, err)
		return child
	}
	closed := lead("msg-1$$call-a", "closed-lead", "Backfill decay")
	specialist := newChild(t, svc, closed.ID, "msg-2$$call-s")
	_, err = svc.CreateSubagent(ctx, session.Subagent{
		SessionID: specialist.ID, ParentSessionID: closed.ID, Origin: session.SubagentOriginTask, AgentType: "fixer", Depth: 4,
	})
	require.NoError(t, err)
	grandchild := newChild(t, svc, specialist.ID, "msg-3$$call-g")
	sibling := lead("msg-1$$call-b", "sibling-lead", "Same chief message")
	closeLead(t, conn, closed.ID, time.Unix(500, 0))
	recordSteps(t, conn, costs(closed.ID, 1), costs(specialist.ID, 2), costs(grandchild.ID, 4), costs(sibling.ID, 8))

	got, err := svc.UsageSummary(ctx, 1000, 2000, chief.ID)

	require.NoError(t, err)
	require.Len(t, got.Chiefs, 1)
	require.InDelta(t, 15, got.Chiefs[0].Cost, 1e-9)
	require.InDelta(t, 0, got.Chiefs[0].OwnCost, 1e-9)
	leads := got.Chiefs[0].Leads
	require.Len(t, leads, 2, "one row per lead: children roll up, and a shared prefix doesn't merge leads")
	require.Equal(t, session.LeadUsage{SessionID: closed.ID, Cost: leads[0].Cost, Handle: "closed-lead", Label: "Backfill decay"}, leads[0])
	require.InDelta(t, 7, leads[0].Cost, 1e-9, "the lead, its specialist and the specialist's child")
	require.Equal(t, session.LeadUsage{SessionID: sibling.ID, Cost: leads[1].Cost, Handle: "sibling-lead", Label: "Same chief message"}, leads[1])
	require.InDelta(t, 8, leads[1].Cost, 1e-9)
}
