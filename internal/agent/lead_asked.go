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
// nil askedRun, a run from before it existed, asks nothing.
type askedRun struct {
	mu sync.Mutex
	// answer, when set, is the chief's ask the run's prompt answers.
	answer *askAnswer
	// typed is the prompt as the user typed it, before skills and
	// commands were rendered into it, when typedKnown.
	typed      string
	typedKnown bool
	// untyped is set on a run a prompt the user didn't type started.
	untyped bool
	// forwarded is set on a run a forward to the chief started, whose
	// prompt is headed "About <handle>: ".
	forwarded bool
	begun     bool
	origin    *session.LeadAsked
	wake      bool
	// wokeByReport is set when the notice that started a wake carried a
	// lead's waking report and no job events.
	wokeByReport bool
	questioned   bool
	// heard is set once a notice has reached the run.
	heard bool
	// reporters are the child sessions whose reports reached the run.
	reporters []string
	// unnamedReport is set once a report reached the run from a child it
	// can't name.
	unnamedReport bool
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
// on one line when it attaches an item to discuss.
var quoteHeading = regexp.MustCompile(`^About @[a-z0-9][a-z0-9-]* \([^)\n]*\):(?: [^\n]*)?(?:\n|$)`)

// replyHeading heads a quote of the chief's reply on a prompt that's about
// an item, so the chief's words aren't read as the item's.
var replyHeading = regexp.MustCompile(`^You wrote:(?:\n|$)`)

// withoutQuotes returns prompt without the quotes that head it, headed or
// bare, in any order.
func withoutQuotes(prompt string) string {
	for {
		rest := strings.TrimLeft(prompt, "\n")
		if quoteHeading.MatchString(rest) || replyHeading.MatchString(rest) {
			_, rest, _ = strings.Cut(rest, "\n")
			rest = strings.TrimLeft(rest, "\n")
		} else if !strings.HasPrefix(rest, ">") {
			return rest
		}
		for strings.HasPrefix(rest, ">") {
			_, rest, _ = strings.Cut(rest, "\n")
		}
		prompt = rest
	}
}

// beginPrompt records the user's prompt, sent as messageID, as what
// started the run, unless something already did or the user didn't type it: as
// typed when known, else with its skills and commands collapsed to their
// names, and without the quotes heading it or, on a forward, its prefix.
// A prompt with nothing written but those records nothing.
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
	if r.untyped {
		return
	}
	if r.answer != nil {
		r.origin = &session.LeadAsked{
			Kind: session.LeadAskedAnswer, Question: firstLine(r.answer.ask.Body), Text: cutChars(r.answer.text, askedMaxChars),
			At: at.UnixMilli(), ChiefMessageID: messageID,
		}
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

// delivered records the notices one delivery brought the run, and
// whether it carried job events. A call's notice counts as a report unless
// it's aside, a closed or waiting lead's: the chief may redo a cancelled or
// interrupted call's work. A waking update, a watch's or a lead's job
// notice, comes from no lead the run can name.
func (r *askedRun) delivered(results []jobevents.ChildResult, jobs bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	reported := false
	for _, res := range results {
		switch {
		case res.Kind == jobevents.ResultChild && !res.Aside:
			reported = true
			switch {
			case res.Source == "":
				r.unnamedReport = true
			case !slices.Contains(r.reporters, res.Source):
				r.reporters = append(r.reporters, res.Source)
			}
		case res.Kind == jobevents.ResultQuestion:
			r.questioned = true
		case res.Kind == jobevents.ResultUpdate && res.Wake != jobevents.WakeNever:
			r.unnamedReport = true
		}
	}
	if r.wake && !r.heard {
		r.wokeByReport = reported && !jobs
	}
	r.heard = true
}

// carried records the sources of a notice that carried results the run's
// branch missed, ok when it had them. Their reports don't say which child
// sent them.
func (r *askedRun) carried(sources message.NoticeSourcesContent, ok bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !ok || slices.ContainsFunc(sources.Sources, func(src message.NoticeSource) bool { return src.Kind == message.NoticeSourceResult }) {
		r.unnamedReport = true
	}
}

// forLead returns what a lead the run starts now was asked: the prompt or
// answer that started the run, or the session to inherit from, the one
// lead whose report woke it. Both are empty when that isn't known for
// sure: a run that heard a report or a lead's question may be acting on
// it, and a wake by a job or several leads has no one ask behind it.
func (r *askedRun) forLead() (*session.LeadAsked, string) {
	if r == nil {
		return nil, ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.unnamedReport || r.questioned:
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
