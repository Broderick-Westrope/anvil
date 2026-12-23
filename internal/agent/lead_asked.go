package agent

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/commands"
	"github.com/Broderick-Westrope/anvil/internal/jobevents"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/skills"
)

// askedMaxChars bounds the prompt or answer a lead keeps as what the user
// asked.
const askedMaxChars = 500

// askedRun follows one run, across its continuations, for what the leads
// it starts were asked: the user's prompt or answer that started it, or
// the lead reports that woke it, and every lead report delivered since. A
// nil askedRun asks nothing.
type askedRun struct {
	mu sync.Mutex
	// answer, when set, is the chief's ask the run's prompt answers.
	answer *askAnswer
	// typed is the prompt as the user typed it, before skills and
	// commands were rendered into it, when typedKnown.
	typed      string
	typedKnown bool
	untyped    bool
	forwarded  bool
	begun      bool
	origin     *session.LeadAsked
	wake       bool
	// wokeByReport is set when the only report in the notice that started
	// a wake that could have woken it was one lead's.
	wokeByReport bool
	// unsure is set once the run heard something no lead's ask stands
	// behind, which it may be acting on.
	unsure    bool
	heard     bool
	reporters []string
}

type askedRunKey struct{}

func withAskedRun(ctx context.Context, r *askedRun) context.Context {
	return context.WithValue(ctx, askedRunKey{}, r)
}

func askedRunOf(ctx context.Context) *askedRun {
	r, _ := ctx.Value(askedRunKey{}).(*askedRun)
	return r
}

// forwardPrefix is what heads a forward: a message the user sent a stopped
// lead, which went to the chief instead.
var forwardPrefix = regexp.MustCompile(`^About @?[a-z0-9][a-z0-9-]*: `)

// quoteHeading heads a quote the GUI puts on a prompt: "About @<handle>
// (<kind>):" over its "> " lines, or "About @<handle> (<kind>): <snippet>"
// on one line when it attaches an item to discuss. The GUI writes these in
// gui/src/chat.rs (sheet_heading), gui/src/app.rs (Attach::quote) and
// gui/src/quote.rs (CHIEF_WROTE, blockquote), whose tests pin them; change
// them together.
var quoteHeading = regexp.MustCompile(`^About @[a-z0-9][a-z0-9-]* \([^)\n]*\):(?: [^\n]*)?(?:\n|$)`)

// replyHeading heads a quote of the chief's reply on a prompt that's about
// an item, so the chief's words aren't read as the item's.
var replyHeading = regexp.MustCompile(`^You wrote:(?:\n|$)`)

// withoutQuotes returns prompt without the quotes that head it, headed or
// bare, in any order. A quote line is ">" or starts "> ", as the GUI writes
// them, so ">=1.22" is the user's own words.
func withoutQuotes(prompt string) string {
	for {
		rest := withoutBlankLines(prompt)
		if quoteHeading.MatchString(rest) || replyHeading.MatchString(rest) {
			_, rest, _ = strings.Cut(rest, "\n")
			rest = withoutBlankLines(rest)
		} else if !startsQuoteLine(rest) {
			return rest
		}
		for startsQuoteLine(rest) {
			_, rest, _ = strings.Cut(rest, "\n")
		}
		prompt = rest
	}
}

func startsQuoteLine(s string) bool {
	line, _, _ := strings.Cut(s, "\n")
	return line == ">" || strings.HasPrefix(line, "> ")
}

// withoutBlankLines returns s without the lines of only whitespace that
// head it.
func withoutBlankLines(s string) string {
	for {
		line, rest, found := strings.Cut(s, "\n")
		if strings.TrimSpace(line) != "" {
			return s
		}
		if !found {
			return ""
		}
		s = rest
	}
}

// beginPrompt records the user's answer, or prompt, sent as messageID, as
// what started the run, unless something already did. An answer's prompt is
// untyped, as Anvil headed it, so its answer is kept apart; any other
// untyped prompt records nothing. A prompt is kept as typed when known, else
// with its skills and commands collapsed to their names, and without the
// quotes heading it or, on a forward, its prefix. A prompt with nothing
// written but those records nothing.
func (r *askedRun) beginPrompt(prompt string, attachments []message.Attachment, messageID string, at time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.begun {
		return
	}
	r.begun = true
	if r.answer != nil {
		r.origin = &session.LeadAsked{
			Kind: session.LeadAskedAnswer, Question: firstLine(r.answer.ask.Body), Text: cutChars(r.answer.text, askedMaxChars),
			At: at.UnixMilli(), ChiefMessageID: messageID,
		}
		return
	}
	if r.untyped {
		return
	}
	typed := prompt
	if r.typedKnown {
		typed = r.typed
	}
	typed = skills.CollapseContentXML(commands.CollapseExpansionXML(typed))
	if r.forwarded {
		typed = forwardPrefix.ReplaceAllString(typed, "")
	}
	typed = strings.TrimSpace(withoutQuotes(typed))
	if typed == "" {
		return
	}
	r.origin = &session.LeadAsked{Kind: session.LeadAskedPrompt, Text: askedText(typed, attachments), At: at.UnixMilli(), ChiefMessageID: messageID}
}

// beginWake records that notices started the run, unless something
// already did.
func (r *askedRun) beginWake() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.begun {
		return
	}
	r.begun = true
	r.wake = true
}

// delivered records the notices one delivery brought the run, and whether it
// carried job events. Only a call's notice names a lead, and counts as its
// report unless it's aside (a closed lead's, whose work is finished): the
// chief may act on a waiting lead's or redo a cancelled call's. Job events, a
// lead's question, an update (a watch's, or "You answered"), a notice from a
// child the run can't name, and a report whose call took the user's input
// (his message or answer, which the lead's ask may no longer cover) have no
// lead's ask behind them.
func (r *askedRun) delivered(results []jobevents.ChildResult, jobs bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if jobs {
		r.unsure = true
	}
	var wakers []string
	for _, res := range results {
		switch {
		case res.Aside:
		case res.Kind != jobevents.ResultChild || res.Source == "" || !res.Unsteered:
			r.unsure = true
		default:
			if !slices.Contains(r.reporters, res.Source) {
				r.reporters = append(r.reporters, res.Source)
			}
			if res.Wake != jobevents.WakeNever && !slices.Contains(wakers, res.Source) {
				wakers = append(wakers, res.Source)
			}
		}
	}
	if r.wake && !r.heard {
		r.wokeByReport = len(wakers) == 1
	}
	r.heard = true
}

// carried records a notice that carried results the run's branch missed.
// It doesn't say which child sent each report, or whether it woke the
// run, so the run may be acting on any of them.
func (r *askedRun) carried() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unsure = true
}

// forLead returns what a lead the run starts now was asked: the prompt or
// answer that started the run, or the session to inherit from, the one
// lead whose report, from a call that took nothing from the user, woke
// it. Both are empty when that isn't known for sure: a run that heard a
// report or a lead's question may be acting on it, and a wake by a job or
// several leads has no one ask behind it.
func (r *askedRun) forLead() (*session.LeadAsked, string) {
	if r == nil {
		return nil, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.unsure:
	case r.origin != nil && len(r.reporters) == 0:
		asked := *r.origin
		return &asked, ""
	case r.wokeByReport && len(r.reporters) == 1:
		return nil, r.reporters[0]
	}
	return nil, ""
}

// askedText is a prompt as a lead keeps it: its first characters as
// typed, then its attachments by name.
func askedText(prompt string, attachments []message.Attachment) string {
	text := cutChars(prompt, askedMaxChars)
	var names []string
	for _, a := range attachments {
		names = append(names, a.FileName)
	}
	if len(names) > 0 {
		text += "\nAttached: " + strings.Join(names, ", ")
	}
	return text
}

func cutChars(s string, n int) string {
	runes := []rune(s)
	return string(runes[:min(len(runes), n)])
}

// leadAsked returns what the user asked that led the chief's run in ctx to
// start a lead: the run's own prompt or answer, or what the one lead whose
// report woke it was asked, via that lead. It returns nil when that isn't
// known for sure, or can't be read.
func (c *coordinator) leadAsked(ctx context.Context) *session.LeadAsked {
	asked, from := askedRunOf(ctx).forLead()
	if from == "" {
		return asked
	}
	lead, ok, err := c.sessions.GetLead(ctx, from)
	if err != nil {
		slog.Warn("Failed to read what the reporting lead was asked", "lead", from, "error", err)
		return nil
	}
	if !ok || lead.Asked == nil {
		return nil
	}
	sub, err := c.sessions.GetSubagent(ctx, from)
	if err != nil {
		slog.Warn("Failed to read the reporting lead's handle", "lead", from, "error", err)
		return nil
	}
	inherited := *lead.Asked
	inherited.Via = sub.Handle
	return &inherited
}
