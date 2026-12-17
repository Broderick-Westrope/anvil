package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

// ChiefEndpoints lists the live listening instances that hold a chief.
func ChiefEndpoints(dataDir string) ([]api.Endpoint, error) {
	dir := filepath.Join(dataDir, "run")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("no listening Anvil instances (%s): %w", dir, err)
	}
	var out []api.Endpoint
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var ep api.Endpoint
		if json.Unmarshal(raw, &ep) != nil || !alive(ep.PID) || len(ep.ChiefSessionIDs) == 0 {
			continue
		}
		out = append(out, ep)
	}
	return out, nil
}

// ReviewSubmitter sends review.submit to one endpoint, with owner_only
// set as asked.
type ReviewSubmitter func(ctx context.Context, ep api.Endpoint, ownerOnly bool) (api.ReviewResult, error)

// RouteReview sends a review to whoever owns its branch among endpoints,
// without knowing which chief that is: first to each endpoint asking only
// for the owning lead, then, when no endpoint owns it and exactly one
// chief listens, to that chief. An endpoint that can't be
// reached or doesn't know review.submit (a stale socket, an older build) is
// skipped in the first pass; with several chiefs and no owner it fails,
// naming them, rather than guess.
func RouteReview(ctx context.Context, endpoints []api.Endpoint, submit ReviewSubmitter) (api.ReviewResult, api.Endpoint, error) {
	if len(endpoints) == 0 {
		return api.ReviewResult{}, api.Endpoint{}, errors.New("no listening Anvil instance holds a chief")
	}
	var answered []api.Endpoint
	var skipped error
	for _, ep := range endpoints {
		got, err := submit(ctx, ep, true)
		if err == nil {
			return got, ep, nil
		}
		var wire *api.Error
		switch {
		case !errors.As(err, &wire), wire.Reason == api.ReasonUnknownMethod:
			skipped = fmt.Errorf("instance %d: %w", ep.PID, err)
		case wire.Reason == api.ReasonNotOwner:
			answered = append(answered, ep)
		default:
			return api.ReviewResult{}, ep, err
		}
	}
	switch {
	case len(answered) == 0:
		return api.ReviewResult{}, api.Endpoint{}, skipped
	case len(endpoints) == 1:
		got, err := submit(ctx, answered[0], false)
		return got, answered[0], err
	case skipped != nil:
		// The skipped instance may hold the owning lead.
		return api.ReviewResult{}, api.Endpoint{}, fmt.Errorf("no answering lead owns this branch, and an instance didn't answer, so it can't tell whose it is: %w", skipped)
	}
	pids := make([]string, 0, len(answered))
	for _, ep := range answered {
		pids = append(pids, strconv.Itoa(ep.PID))
	}
	return api.ReviewResult{}, api.Endpoint{}, fmt.Errorf("no lead owns this branch, and several chiefs listen (pids %s), so it can't tell whose it is", strings.Join(pids, ", "))
}
