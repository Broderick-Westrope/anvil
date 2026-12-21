package model

import (
	"charm.land/lipgloss/v2"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/ui/styles"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
)

// leadState is how a chief window shows a lead, in priority order: a lead
// in two states shows the first, and the Leads panel groups in this order.
type leadState int

const (
	leadNeedsYou leadState = iota
	leadError
	leadWorking
	leadWaiting
	leadDone
	leadInterrupted
	leadIdle
	leadStateCount
)

// leadStates is how each leadState shows: its word, glyph and colour.
var leadStates = [leadStateCount]struct {
	word, glyph string
	style       func(t *styles.Styles) lipgloss.Style
}{
	leadNeedsYou:    {"needs you", "?", func(t *styles.Styles) lipgloss.Style { return t.Leads.NeedsYou }},
	leadError:       {"error", "×", func(t *styles.Styles) lipgloss.Style { return t.Leads.Error }},
	leadWorking:     {"working", "●", func(t *styles.Styles) lipgloss.Style { return t.Leads.Working }},
	leadWaiting:     {"waiting", "◌", func(t *styles.Styles) lipgloss.Style { return t.Leads.Working }},
	leadDone:        {"done", "✓", func(t *styles.Styles) lipgloss.Style { return t.Leads.Done }},
	leadInterrupted: {"interrupted", "!", func(t *styles.Styles) lipgloss.Style { return t.Leads.Interrupted }},
	leadIdle:        {"idle", "○", func(t *styles.Styles) lipgloss.Style { return t.Leads.Idle }},
}

func (s leadState) String() string { return leadStates[s].word }

func (s leadState) glyph() string { return leadStates[s].glyph }

func (s leadState) style(t *styles.Styles) lipgloss.Style { return leadStates[s].style(t) }

// leadView is a lead as the chief window shows it.
type leadView struct {
	lead  workspace.ChiefLead
	state leadState
	// asking are the questions left for the user; withChief the open ones
	// still with the chief. A dismissal in flight is in neither.
	asking, withChief []session.LeadQuestion
}

// viewLead derives how lead shows: its state, under the user's questions
// and with an ended call the user has seen shown idle. chiefBusy is
// whether the chief's own turn runs, and onScreen whether the user is
// viewing the lead, which counts as having seen how its last call ended.
func viewLead(lead workspace.ChiefLead, chiefBusy, onScreen bool) leadView {
	v := leadView{lead: lead}
	for _, q := range lead.Questions {
		if q.Dismissal {
			continue
		}
		if leftForUser(q, chiefBusy) {
			v.asking = append(v.asking, q)
		} else if q.State == session.QuestionOpen {
			v.withChief = append(v.withChief, q)
		}
	}
	seen := onScreen || lead.EndSeen()
	switch {
	case len(v.asking) > 0:
		v.state = leadNeedsYou
	case lead.Display == session.LeadError && !seen:
		v.state = leadError
	case lead.Display == session.LeadWorking:
		v.state = leadWorking
	case lead.Display == session.LeadWaiting:
		v.state = leadWaiting
	case lead.Display == session.LeadDone && !seen:
		v.state = leadDone
	case lead.Display == session.LeadInterrupted:
		v.state = leadInterrupted
	default:
		v.state = leadIdle
	}
	return v
}

// leftForUser reports whether q waits on the user: no answer to it is in
// flight, and the chief proposed one, or it's open while the chief is idle
// and the chief has had it (delivered, or its wake held). Either the chief
// asked him or it can't act.
func leftForUser(q session.LeadQuestion, chiefBusy bool) bool {
	if q.AnswerSentAt != 0 {
		return false
	}
	switch q.State {
	case session.QuestionProposed:
		return true
	case session.QuestionOpen:
		return !chiefBusy && (q.NotifiedAt > 0 || q.WakeHeldAt > 0)
	}
	return false
}
