package session_test

import (
	"database/sql"
	"testing"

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

// step records a step of sessionID that finished at finished (Unix
// milliseconds), as the usage recorder would.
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

// costs is a step of sessionID at 1000 costing cost at the input price.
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
