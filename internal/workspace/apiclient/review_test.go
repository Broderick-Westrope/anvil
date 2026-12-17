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

func TestRouteReviewSkipsUnreachableEndpoints(t *testing.T) {
	t.Parallel()
	refused := errors.New("connection refused")
	submit := func(_ context.Context, ep api.Endpoint, ownerOnly bool) (api.ReviewResult, error) {
		switch {
		case ep.PID == 1:
			return api.ReviewResult{}, refused
		case ep.PID == 2:
			return api.ReviewResult{}, &api.Error{Reason: api.ReasonUnknownMethod}
		case ownerOnly:
			return api.ReviewResult{}, notOwner
		}
		return api.ReviewResult{SessionID: "chief"}, nil
	}

	_, _, err := apiclient.RouteReview(t.Context(), []api.Endpoint{{PID: 1}, {PID: 2}, {PID: 3}}, submit)
	require.ErrorContains(t, err, "an instance didn't answer", "a chief that didn't answer may own the branch, so it doesn't fall back")

	ownedBy3 := func(ctx context.Context, ep api.Endpoint, ownerOnly bool) (api.ReviewResult, error) {
		if ep.PID == 3 {
			return api.ReviewResult{SessionID: "lead"}, nil
		}
		return submit(ctx, ep, ownerOnly)
	}
	_, ep, err := apiclient.RouteReview(t.Context(), []api.Endpoint{{PID: 1}, {PID: 2}, {PID: 3}}, ownedBy3)
	require.NoError(t, err)
	require.Equal(t, 3, ep.PID, "an owner past an unreachable instance still gets it")

	_, _, err = apiclient.RouteReview(t.Context(), []api.Endpoint{{PID: 1}}, submit)
	require.ErrorIs(t, err, refused)
}

func TestRouteReviewStopsAtARefusal(t *testing.T) {
	t.Parallel()
	_, _, err := apiclient.RouteReview(t.Context(), []api.Endpoint{{PID: 1}, {PID: 2}}, func(context.Context, api.Endpoint, bool) (api.ReviewResult, error) {
		return api.ReviewResult{}, &api.Error{Reason: api.ReasonBadRequest, Message: "no comments"}
	})
	require.ErrorContains(t, err, "no comments")
}
