package agent

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"charm.land/fantasy"

	"github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
)

const (
	SessionSearchToolName = "session_search"
	SessionReadToolName   = "session_read"
)

const (
	sessionSearchDescription = "Search your leads' saved sessions without interrupting them: each lead's newest 500 messages, and closed leads only when handle names them or include_closed is set. Returns hits only (handle, message id, position, kind, snippet); read around one with session_read. Use it to check a lead's work, such as its commit (kind=tool_call), or to find what to excerpt into a new lead's brief."
	sessionReadDescription   = "Read messages from one of your leads' sessions, closed ones included, around a message id from session_search, or its newest messages. Doesn't interrupt it."
)

const (
	// maxSearchHits bounds session_search's output, and maxSearchMessages
	// the messages it scans in each lead, newest first, and session_read
	// reads from.
	maxSearchHits     = 40
	maxSearchMessages = 500
	// snippetContext is how many bytes of context a hit shows each side.
	snippetContext = 80
	// readPartLimit and readPartLimitFull bound each part session_read
	// shows, without and with full.
	readPartLimit     = 600
	readPartLimitFull = 20000
)

// sessionPartKinds are the kinds session_search filters by.
var sessionPartKinds = []string{"user", "agent", "tool_call", "tool_result"}

type sessionSearchParams struct {
	Pattern            string `json:"pattern" description:"Text to find (case-insensitive)\\, or an RE2 regular expression when regex is set"`
	Handle             string `json:"handle,omitempty" description:"The lead's handle or a glob such as herdr-*; every lead when omitted"`
	Regex              bool   `json:"regex,omitempty" description:"Treat pattern as an RE2 regular expression"`
	Kind               string `json:"kind,omitempty" description:"Only search one kind of part,enum=user,enum=agent,enum=tool_call,enum=tool_result"`
	IncludeToolResults bool   `json:"include_tool_results,omitempty" description:"Also search tool results\\, which are left out by default"`
	IncludeClosed      bool   `json:"include_closed,omitempty" description:"Also search closed leads\\, which are left out unless handle is given"`
}

type sessionReadParams struct {
	Handle    string `json:"handle" description:"The lead's handle"`
	MessageID string `json:"message_id,omitempty" description:"A message id from session_search; the newest messages when omitted"`
	Before    *int   `json:"before,omitempty" description:"Messages to show before it (default 2\\, or 5 without message_id)"`
	After     *int   `json:"after,omitempty" description:"Messages to show after it (default 2)"`
	Full      bool   `json:"full,omitempty" description:"Show long parts in full instead of shortened"`
}

// sessionPart is one searchable part of a message.
type sessionPart struct{ kind, text string }

// sessionParts splits msg into the parts session_search and session_read
// show. Parts without text, such as finishes, are left out.
func sessionParts(msg message.Message) []sessionPart {
	textKind := "agent"
	if msg.Role == message.User {
		textKind = "user"
	}
	var parts []sessionPart
	for _, part := range msg.Parts {
		switch p := part.(type) {
		case message.TextContent:
			parts = append(parts, sessionPart{textKind, p.Text})
		case message.InjectionContent:
			parts = append(parts, sessionPart{"user", p.Text})
		case message.ToolCall:
			parts = append(parts, sessionPart{"tool_call", p.Name + " " + p.Input})
		case message.ToolResult:
			parts = append(parts, sessionPart{"tool_result", p.Name + ": " + p.Content})
		}
	}
	return parts
}

// matcher returns a function that finds pattern in a string, as a byte
// range, or says why pattern is unusable.
func matcher(pattern string, regex bool) (func(string) []int, error) {
	if pattern == "" {
		return nil, fmt.Errorf("pattern is required")
	}
	if regex {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("bad regex: %w", err)
		}
		return re.FindStringIndex, nil
	}
	re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(pattern))
	return re.FindStringIndex, nil
}

// cutBytes cuts s to at most n bytes without splitting a character.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// snippet is the hit at loc in text with some context, on one line.
func snippet(text string, loc []int) string {
	start, end := max(0, loc[0]-snippetContext), min(len(text), loc[1]+snippetContext)
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	return strings.Join(strings.Fields(text[start:end]), " ")
}

// leadStatuses returns the leads of the chief session in ctx, closed ones
// included.
func (c *coordinator) leadStatuses(ctx context.Context) ([]session.ChiefLead, error) {
	return c.sessions.ChiefLeads(ctx, tools.GetSessionFromContext(ctx), true)
}

// sessionSearch is one session_search query.
type sessionSearch struct {
	match func(string) []int
	// kind, when set, is the only kind searched.
	kind string
	// toolResults includes tool results when no kind is set.
	toolResults bool
}

func (s sessionSearch) searches(kind string) bool {
	if s.kind != "" {
		return kind == s.kind
	}
	return kind != "tool_result" || s.toolResults
}

// hits are the query's hits in msgs, the messages of lead handle, from
// position from on, one line each.
func (s sessionSearch) hits(handle string, msgs []message.Message, offset int) []string {
	var hits []string
	for i, msg := range msgs {
		pos := offset + i
		for _, part := range sessionParts(msg) {
			if !s.searches(part.kind) {
				continue
			}
			if loc := s.match(part.text); loc != nil {
				hits = append(hits, fmt.Sprintf("%s message=%s pos=%d %s: %s\n", handle, msg.ID, pos, part.kind, snippet(part.text, loc)))
			}
		}
	}
	return hits
}

func (c *coordinator) sessionSearchTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(SessionSearchToolName, sessionSearchDescription,
		func(ctx context.Context, params sessionSearchParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			match, err := matcher(params.Pattern, params.Regex)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			search := sessionSearch{match: match, kind: params.Kind, toolResults: params.IncludeToolResults}
			if params.Kind != "" && !slices.Contains(sessionPartKinds, params.Kind) {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("unknown kind %q; use one of %s", params.Kind, strings.Join(sessionPartKinds, ", "))), nil
			}
			leads, err := c.leadStatuses(ctx)
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			glob := strings.TrimPrefix(params.Handle, "@")
			if _, err := path.Match(glob, ""); err != nil {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("bad handle glob %q: %s", params.Handle, err)), nil
			}
			var hits, capped []string
			for _, lead := range leads {
				if ok, _ := path.Match(glob, lead.Handle); glob != "" && !ok {
					continue
				}
				if lead.ClosedAt != 0 && glob == "" && !params.IncludeClosed {
					continue
				}
				msgs, skipped, err := c.messages.ListNewest(ctx, lead.SessionID, maxSearchMessages)
				if err != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("read lead %s: %w", lead.Handle, err)
				}
				if skipped > 0 {
					capped = append(capped, lead.Handle)
				}
				hits = append(hits, search.hits(lead.Handle, msgs, skipped)...)
			}
			return fantasy.NewTextResponse(searchResult(hits, capped)), nil
		})
}

// searchResult renders hits, saying when the leads capped had more
// messages than were searched.
func searchResult(hits, capped []string) string {
	if len(hits) == 0 && len(capped) == 0 {
		return "No matches."
	}
	var b strings.Builder
	if len(hits) == 0 {
		b.WriteString("No matches.\n")
	}
	for _, hit := range hits[:min(len(hits), maxSearchHits)] {
		b.WriteString(hit)
	}
	if more := len(hits) - maxSearchHits; more > 0 {
		fmt.Fprintf(&b, "... %d more hits; narrow the pattern, kind or handle.\n", more)
	}
	if len(capped) > 0 {
		fmt.Fprintf(&b, "Only the newest %d messages of each lead were searched, so older ones in %s weren't.\n", maxSearchMessages, strings.Join(capped, ", "))
	}
	return b.String()
}

func (c *coordinator) sessionReadTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(SessionReadToolName, sessionReadDescription,
		func(ctx context.Context, params sessionReadParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			leads, err := c.leadStatuses(ctx)
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			handle := strings.TrimPrefix(params.Handle, "@")
			i := slices.IndexFunc(leads, func(l session.ChiefLead) bool { return l.Handle == handle })
			if i < 0 {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("You have no lead %q; lead_list shows your leads.", params.Handle)), nil
			}
			msgs, skipped, err := c.messages.ListNewest(ctx, leads[i].SessionID, maxSearchMessages)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("read lead %s: %w", handle, err)
			}
			if len(msgs) == 0 {
				return fantasy.NewTextResponse("Lead " + handle + " has no messages yet."), nil
			}
			centre, before, after := len(msgs)-1, 5, 0
			if params.MessageID != "" {
				centre = slices.IndexFunc(msgs, func(m message.Message) bool { return m.ID == params.MessageID })
				if centre < 0 {
					return fantasy.NewTextErrorResponse(fmt.Sprintf("Lead %s has no message %q among its newest %d.", handle, params.MessageID, maxSearchMessages)), nil
				}
				before, after = 2, 2
			}
			if params.Before != nil {
				before = max(*params.Before, 0)
			}
			if params.After != nil {
				after = max(*params.After, 0)
			}
			limit := readPartLimit
			if params.Full {
				limit = readPartLimitFull
			}
			var b strings.Builder
			for pos := max(0, centre-before); pos <= min(len(msgs)-1, centre+after); pos++ {
				msg := msgs[pos]
				fmt.Fprintf(&b, "--- pos=%d message=%s role=%s\n", skipped+pos, msg.ID, msg.Role)
				for _, part := range sessionParts(msg) {
					text := cutBytes(part.text, limit)
					if more := len(part.text) - len(text); more > 0 {
						text += fmt.Sprintf("... [%d more bytes; full=true shows them]", more)
					}
					fmt.Fprintf(&b, "[%s] %s\n", part.kind, text)
				}
			}
			return fantasy.NewTextResponse(b.String()), nil
		})
}
