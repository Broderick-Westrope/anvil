package remote_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/shell"
)

func jobIDs(jobs []shell.JobInfo) []string {
	var ids []string
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	return ids
}

func TestTheLastWindowIsAskedAboutTheHostsRunningJobs(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		clients int
		want    []string
	}{
		"the last window":     {clients: 1, want: []string{"1"}},
		"another is attached": {clients: 2},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result("client.count", api.ClientCount{Clients: tc.clients})
			w := attach(t, f)
			stream(t, w)
			f.publish(t, api.ScopeProject, api.EventJobChanged, api.Job{ID: "1", SessionID: "s"})
			f.publish(t, api.ScopeProject, api.EventJobChanged, api.Job{ID: "2", SessionID: "s", Done: true})
			settle(t, w)

			jobs, err := w.QuitJobs(t.Context())

			require.NoError(t, err)
			require.Equal(t, tc.want, jobIDs(jobs))
		})
	}
}

func TestTheQuitPromptsChoiceReachesTheHost(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("job.keep", struct{}{})
	f.result("job.kill", struct{}{})
	w := attach(t, f)

	require.NoError(t, w.KeepJobs(t.Context(), []string{"1", "3"}))
	require.NoError(t, w.KillJobs(t.Context(), []string{"2"}))

	require.Equal(t, []map[string]any{{"ids": []any{"1", "3"}}}, f.callsTo("job.keep"))
	require.Equal(t, []map[string]any{{"ids": []any{"2"}}}, f.callsTo("job.kill"))
}
