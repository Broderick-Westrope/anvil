package apiserver

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/testutil/branchfixture"
	"github.com/stretchr/testify/require"
)

// newTestLeadChanges builds on a branchfixture, which sets the environment
// with t.Setenv, so its tests can't call t.Parallel.
func newTestLeadChanges(t *testing.T) *leadChanges {
	t.Helper()
	f := branchfixture.New(t)
	return New(f.Context, f.Workspace, "test-build").changes
}

// entry returns a copy of a lead's entry, read under the lock.
func (c *leadChanges) entry(leadID string) changesEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return *c.entries[leadID]
}

func (c *leadChanges) seed(leadID string, e changesEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[leadID] = &e
}

func TestALeadSeenForTheFirstTimeIsRead(t *testing.T) {
	c := newTestLeadChanges(t)

	c.attach(&api.Lead{SessionID: "lead", FinishedAt: 1})

	require.Eventually(t, func() bool { return !c.entry("lead").readAt.IsZero() }, 5*time.Second, 10*time.Millisecond,
		"even a lead that finished at the epoch's first second is read once")
}

func TestAttachReadsALeadOnlyWhenItFinishesOrIsWanted(t *testing.T) {
	const finished = 5
	longAgo := time.Now().Add(-time.Hour)
	tests := map[string]struct {
		entry       changesEntry
		wantReading bool
		wantTimer   bool
		stillWanted bool
	}{
		"unchanged and unwanted": {entry: changesEntry{finishedAt: finished, readAt: longAgo}},
		"wanted, read long ago":  {entry: changesEntry{finishedAt: finished, readAt: longAgo, wanted: true}, wantReading: true},
		"wanted, read just now": {
			entry:     changesEntry{finishedAt: finished, readAt: time.Now(), wanted: true},
			wantTimer: true, stillWanted: true,
		},
		"wanted, read just over the interval ago": {
			entry:       changesEntry{finishedAt: finished, readAt: time.Now().Add(-changesInterval - time.Second), wanted: true},
			wantReading: true,
		},
		"wanted, read most of the interval ago": {
			entry:     changesEntry{finishedAt: finished, readAt: time.Now().Add(-changesInterval + 5*time.Second), wanted: true},
			wantTimer: true, stillWanted: true,
		},
		"wanted while already reading": {
			entry:       changesEntry{finishedAt: finished, readAt: longAgo, wanted: true, reading: true},
			wantReading: true, stillWanted: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			c := newTestLeadChanges(t)
			// A full read queue holds any read attach starts, so the
			// entry still shows it.
			for range changesReads {
				c.reads <- struct{}{}
			}
			c.seed("lead", tc.entry)

			c.attach(&api.Lead{SessionID: "lead", FinishedAt: finished})

			got := c.entry("lead")
			require.Equal(t, tc.wantReading, got.reading, "reading")
			require.Equal(t, tc.wantTimer, got.timer, "timer")
			require.Equal(t, tc.stillWanted, got.wanted, "a started read takes the want; anything else keeps it")
			for range changesReads {
				<-c.reads
			}
		})
	}
}

func TestWantingAnUnknownLeadIsHarmless(t *testing.T) {
	c := newTestLeadChanges(t)
	c.seed("lead", changesEntry{})

	c.want("unknown")
	c.want("lead")

	require.True(t, c.entry("lead").wanted)
}

func TestMarkingALeadViewedAsksForItsChanges(t *testing.T) {
	f := branchfixture.New(t)
	chief, err := f.Sessions.CreateChiefSession(f.Context, "Chief of staff", "/work")
	require.NoError(t, err)
	f.Config.Overrides().ChiefSessionID = chief.ID
	lead, err := f.Sessions.CreateTaskSession(f.Context, "msg-1$$call-1", chief.ID, "Fix the leak")
	require.NoError(t, err)
	_, err = f.Sessions.CreateLeadSubagent(f.Context, session.Subagent{
		SessionID: lead.ID, ParentSessionID: chief.ID, Origin: session.SubagentOriginTask, AgentType: "lead", Depth: 3,
	}, session.Lead{ChiefSessionID: chief.ID}, session.SubagentCall{ID: lead.ID + "-start", SessionID: lead.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)
	s := New(f.Context, f.Workspace, "test-build")
	leads, err := s.listLeads(t.Context(), chief.ID, false, 0)
	require.NoError(t, err)
	require.Len(t, leads, 1)
	s.changes.seed(lead.ID, changesEntry{finishedAt: leads[0].FinishedAt, readAt: time.Now()})

	_, err = s.leadMarkViewed(t.Context(), nil, sessionRef{SessionID: lead.ID})

	require.NoError(t, err)
	require.True(t, s.changes.entry(lead.ID).wanted, "viewing a lead re-reads its changes once the interval allows")
}
