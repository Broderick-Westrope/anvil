package session

import (
	"context"
	"errors"
	"fmt"

	"github.com/Broderick-Westrope/anvil/internal/db"
)

// ErrUsageRange refuses a usage summary whose range is empty.
var ErrUsageRange = errors.New("a usage summary needs from before to")

// UsageSummary is the list cost of the model steps that finished in
// [From, To), Unix milliseconds, by chief and by lead. It's read from
// step_usage, so it prices each step at the catwalk rates it was recorded
// with: flat-rate and estimated steps cost nothing, and a provider's
// override cost (OpenRouter's) isn't there. Rows are pruned after 90 days.
type UsageSummary struct {
	From, To int64
	// Chiefs are ordered by session ID, each holding a step in range.
	Chiefs []ChiefUsage
}

type ChiefUsage struct {
	ChiefSessionID string
	// Cost is everything spent under the chief, its leads included.
	// OwnCost is its own session's and those of the subagents it ran
	// itself, which aren't leads.
	Cost, OwnCost float64
	// Leads are the chief's leads with a step in range, ordered by
	// session ID.
	Leads []LeadUsage
}

// LeadUsage is a lead's cost: its own session's and every session under
// it.
type LeadUsage struct {
	SessionID string
	Cost      float64
	// Handle and Label name the lead, closed or not.
	Handle, Label string
}

func (s *service) UsageSummary(ctx context.Context, fromMs, toMs int64, chiefSessionID string) (UsageSummary, error) {
	if fromMs >= toMs {
		return UsageSummary{}, fmt.Errorf("usage from %d to %d: %w", fromMs, toMs, ErrUsageRange)
	}
	rows, err := s.q.UsageByChiefAndLead(ctx, db.UsageByChiefAndLeadParams{FromMs: fromMs, ToMs: toMs, ChiefSessionID: chiefSessionID})
	if err != nil {
		return UsageSummary{}, fmt.Errorf("sum usage from %d to %d: %w", fromMs, toMs, err)
	}
	summary := UsageSummary{From: fromMs, To: toMs}
	for _, row := range rows {
		if n := len(summary.Chiefs); n == 0 || summary.Chiefs[n-1].ChiefSessionID != row.ChiefSessionID {
			summary.Chiefs = append(summary.Chiefs, ChiefUsage{ChiefSessionID: row.ChiefSessionID})
		}
		chief := &summary.Chiefs[len(summary.Chiefs)-1]
		chief.Cost += row.Cost
		if row.LeadSessionID == "" {
			chief.OwnCost = row.Cost
			continue
		}
		chief.Leads = append(chief.Leads, LeadUsage{SessionID: row.LeadSessionID, Cost: row.Cost, Handle: row.LeadHandle, Label: row.LeadLabel})
	}
	return summary, nil
}
