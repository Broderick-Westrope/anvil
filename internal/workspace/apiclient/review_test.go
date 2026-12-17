package apiclient_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiclient"
	"github.com/stretchr/testify/require"
)

var notOwner = &api.Error{Reason: api.ReasonNotOwner, Message: "no"}

func TestRouteReview(t *testing.T) {
	t.Parallel()
	a, b := api.Endpoint{PID: 1}, api.Endpoint{PID: 2}
	tests := map[string]struct {
		endpoints []api.Endpoint
		owner     int // the pid owning the branch, or 0
		wantPID   int
		wantErr   string
	}{
		"the second chief owns it": {endpoints: []api.Endpoint{a, b}, owner: 2, wantPID: 2},
		"one chief, no owner":      {endpoints: []api.Endpoint{a}, wantPID: 1},
		"two chiefs, no owner":     {endpoints: []api.Endpoint{a, b}, wantErr: "several chiefs listen (pids 1, 2)"},
		"no chief listens":         {wantErr: "no listening Anvil instance holds a chief"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			submit := func(_ context.Context, ep api.Endpoint, ownerOnly bool) (api.ReviewResult, error) {
				if ep.PID == tc.owner || !ownerOnly {
					return api.ReviewResult{SessionID: "s"}, nil
				}
				return api.ReviewResult{}, notOwner
			}

			_, ep, err := apiclient.RouteReview(t.Context(), tc.endpoints, submit)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantPID, ep.PID)
		})
	}
}

func TestRouteReviewStopsAtAnotherError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, _, err := apiclient.RouteReview(t.Context(), []api.Endpoint{{PID: 1}, {PID: 2}}, func(context.Context, api.Endpoint, bool) (api.ReviewResult, error) {
		return api.ReviewResult{}, boom
	})
	require.ErrorIs(t, err, boom)
}
