package agent

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/stretchr/testify/require"
)

func TestTheChiefGetsTheLeadTools(t *testing.T) {
	t.Parallel()
	c, _ := newReloadTestCoordinator(t, testEnv(t), asChief)

	got := toolNames(c.getOrchestrator())
	for _, name := range []string{LeadListToolName, SessionSearchToolName, SessionReadToolName, LeadCloseToolName} {
		require.Contains(t, got, name)
	}
	lead, err := c.getOrBuildAgent(t.Context(), config.AgentLead, chiefDepth-1, "")
	require.NoError(t, err)
	require.NotContains(t, toolNames(lead), LeadListToolName)
}

func (f *leadQuestionFixture) chiefLeadTool(t *testing.T, name string) fantasy.AgentTool {
	t.Helper()
	for _, tool := range f.c.leadTools(config.AgentOrchestrator, chiefDepth) {
		if tool.Info().Name == name {
			return tool
		}
	}
	t.Fatalf("the chief has no %s tool", name)
	return nil
}

func (f *leadQuestionFixture) leadTool(t *testing.T, name string, input any) string {
	t.Helper()
	resp := runTool(t, f.chiefLeadTool(t, name), f.chief.ID, input)
	require.False(t, resp.IsError, resp.Content)
	return resp.Content
}

func TestLeadListShowsEachLeadsState(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)

	got := f.leadTool(t, LeadListToolName, map[string]any{})
	require.Regexp(t, fmt.Sprintf(`^- %s \("Fix the leak"\): done for \d+s\n$`, f.handle), got)
}

func TestLeadListShowsOpenQuestions(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	id := f.ask(t, "Which branch?\nMore detail.")

	got := f.leadTool(t, LeadListToolName, map[string]any{})
	require.Contains(t, got, fmt.Sprintf("\n  q%d open: Which branch?\n", id))
}

func TestLeadListShowsTheCommandAndInteractive(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	sess, err := f.env.sessions.CreateTaskSession(t.Context(), "msg-9$$call-9", f.chief.ID, "Grill plan")
	require.NoError(t, err)
	_, err = f.env.sessions.CreateLeadSubagent(t.Context(), session.Subagent{
		SessionID: sess.ID, ParentSessionID: f.chief.ID, Handle: "grill-plan", Origin: session.SubagentOriginTask,
		AgentType: config.AgentLead, Depth: chiefDepth - 1,
	}, session.Lead{ChiefSessionID: f.chief.ID, Command: "grill", Arguments: "plans/x.md", Interactive: true}, session.SubagentCall{ID: sess.ID + "-start", SessionID: sess.ID, Kind: session.SubagentCallNew})
	require.NoError(t, err)

	got := f.leadTool(t, LeadListToolName, map[string]any{})
	require.Regexp(t, `\n- grill-plan \("Grill plan", /grill plans/x\.md, interactive\): idle for \d+s\n`, got)
}

func TestLeadListLeavesOutClosedLeadsUnlessAsked(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	markLeadClosed(t, f.env, f.leadID, time.Now().Add(-2*time.Minute))

	require.Equal(t, "No open leads.", f.leadTool(t, LeadListToolName, map[string]any{}))
	got := f.leadTool(t, LeadListToolName, map[string]any{"include_closed": true})
	require.Regexp(t, fmt.Sprintf(`^- %s \("Fix the leak"\): closed for 2m0s\n$`, f.handle), got)
}

func TestCallOwnedElsewhere(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		instanceID string
		pid        int
		want       bool
	}{
		"a live process":      {instanceID: "other", pid: os.Getppid(), want: true},
		"a dead process":      {instanceID: "other", pid: 0},
		"this instance":       {instanceID: testInstanceID, pid: os.Getpid()},
		"a replaced instance": {instanceID: "before-reload", pid: os.Getpid()},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _ := newReloadTestCoordinator(t, testEnv(t), asChief)
			c.instanceID = testInstanceID
			require.Equal(t, tt.want, c.CallOwnedElsewhere(tt.instanceID, tt.pid, 0))
		})
	}
}

// addToolRound stores a tool call and its result in the lead's session.
func (f *leadQuestionFixture) addToolRound(t *testing.T, input, result string) {
	t.Helper()
	_, err := f.env.messages.Create(t.Context(), f.leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "tc-1", Name: "bash", Input: input, Finished: true}},
	})
	require.NoError(t, err)
	_, err = f.env.messages.Create(t.Context(), f.leadID, message.CreateMessageParams{
		Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "tc-1", Name: "bash", Content: result}},
	})
	require.NoError(t, err)
}

func TestSessionSearchFindsTextInLeads(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.addToolRound(t, `{"command":"git commit -m fix"}`, "[main abc123] fix")

	tests := map[string]struct {
		input any
		want  string
	}{
		"a brief":                 {input: map[string]any{"pattern": "FIX IT"}, want: `^` + f.handle + ` message=\S+ pos=0 user: fix it\n$`},
		"an assistant reply":      {input: map[string]any{"pattern": "done", "kind": "agent"}, want: ` pos=1 agent: done\n$`},
		"a tool call":             {input: map[string]any{"pattern": `commit -m \w+`, "regex": true}, want: ` tool_call: bash \{"command":"git commit -m fix"\}\n$`},
		"tool results left out":   {input: map[string]any{"pattern": "abc123"}, want: `^No matches\.$`},
		"tool results when asked": {input: map[string]any{"pattern": "abc123", "include_tool_results": true}, want: ` tool_result: bash: \[main abc123\] fix\n$`},
		"a tool result kind":      {input: map[string]any{"pattern": "abc123", "kind": "tool_result"}, want: ` tool_result: `},
		"a handle glob":           {input: map[string]any{"pattern": "fix it", "handle": "fix-*"}, want: `^` + f.handle + ` `},
		"a glob matching nothing": {input: map[string]any{"pattern": "fix it", "handle": "other-*"}, want: `^No matches\.$`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Regexp(t, tt.want, f.leadTool(t, SessionSearchToolName, tt.input))
		})
	}
}

func TestSessionSearchRefusesABadPattern(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	tests := map[string]map[string]any{
		"empty":     {"pattern": ""},
		"bad regex": {"pattern": "(", "regex": true},
		"bad kind":  {"pattern": "x", "kind": "thought"},
		"bad glob":  {"pattern": "x", "handle": "["},
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := runTool(t, f.chiefLeadTool(t, SessionSearchToolName), f.chief.ID, input)
			require.True(t, resp.IsError, resp.Content)
		})
	}
}

func TestSessionReadShowsTheNewestMessages(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.addToolRound(t, `{"command":"ls"}`, strings.Repeat("x", 700))

	got := f.leadTool(t, SessionReadToolName, map[string]any{"handle": f.handle})
	require.Contains(t, got, "--- pos=0 message=")
	require.Contains(t, got, "role=user\n[user] fix it\n")
	require.Contains(t, got, "[agent] done\n")
	require.Contains(t, got, "--- pos=3 ")
	require.Contains(t, got, "... [106 more bytes; full=true shows them]")

	full := f.leadTool(t, SessionReadToolName, map[string]any{"handle": f.handle, "full": true})
	require.Contains(t, full, strings.Repeat("x", 700)+"\n")
}

func TestLeadToolsShortenTextWithoutSplittingACharacter(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	// "bash: " and 593 bytes put the two-byte é across the 600-byte cut.
	f.addToolRound(t, `{"command":"ls"}`, strings.Repeat("x", 593)+"é and more")
	f.ask(t, strings.Repeat("y", 199)+"é and more")

	read := f.leadTool(t, SessionReadToolName, map[string]any{"handle": f.handle})
	list := f.leadTool(t, LeadListToolName, map[string]any{})

	require.True(t, utf8.ValidString(read), "session_read")
	require.Contains(t, read, strings.Repeat("x", 593)+"... [")
	require.True(t, utf8.ValidString(list), "lead_list")
	require.Contains(t, list, strings.Repeat("y", 199)+"...")
}

func TestCutBytesKeepsWholeCharacters(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		s    string
		n    int
		want string
	}{
		"fits exactly":           {s: "abc", n: 3, want: "abc"},
		"cut inside a character": {s: "aé", n: 2, want: "a"},
		"no character starts":    {s: "\x80\x80\x80", n: 2, want: ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, cutBytes(tt.s, tt.n))
		})
	}
}

func TestSnippetWidensToWholeCharacters(t *testing.T) {
	t.Parallel()
	x79 := strings.Repeat("x", 79)
	tests := map[string]struct {
		text string
		loc  []int
		want string
	}{
		// The context starts and ends one byte inside the é.
		"start inside a character":    {text: "é" + x79 + "hit", loc: []int{81, 84}, want: "é" + x79 + "hit"},
		"end inside a character":      {text: "hit" + x79 + "é", loc: []int{0, 3}, want: "hit" + x79 + "é"},
		"text starting mid-character": {text: "\x80hit", loc: []int{1, 4}, want: "\x80hit"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, snippet(tt.text, tt.loc))
		})
	}
}

func TestSessionReadCentresOnAMessage(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	f.addToolRound(t, `{"command":"ls"}`, "a.go")
	msgs, err := f.env.messages.List(t.Context(), f.leadID)
	require.NoError(t, err)

	got := f.leadTool(t, SessionReadToolName, map[string]any{"handle": f.handle, "message_id": msgs[1].ID, "before": 0, "after": 1})
	require.NotContains(t, got, "pos=0 ")
	require.Contains(t, got, "--- pos=1 message="+msgs[1].ID)
	require.Contains(t, got, "--- pos=2 ")
	require.NotContains(t, got, "pos=3 ")
}

func TestSessionReadShowsTheSixNewestMessagesByDefault(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	for range 3 {
		f.addToolRound(t, `{"command":"ls"}`, "a.go")
	}

	got := f.leadTool(t, SessionReadToolName, map[string]any{"handle": f.handle})

	require.NotContains(t, got, "pos=1 ")
	require.Contains(t, got, "--- pos=2 ")
	require.Contains(t, got, "--- pos=7 ")
}

func TestSessionReadCentresOnTheOldestMessage(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	msgs, err := f.env.messages.List(t.Context(), f.leadID)
	require.NoError(t, err)

	got := f.leadTool(t, SessionReadToolName, map[string]any{"handle": f.handle, "message_id": msgs[0].ID})

	require.Contains(t, got, "--- pos=0 message="+msgs[0].ID)
}

func TestSessionReadSaysWhenALeadHasNoMessages(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	_, err := f.env.conn.ExecContext(t.Context(), `DELETE FROM messages WHERE session_id = ?`, f.leadID)
	require.NoError(t, err)

	got := f.leadTool(t, SessionReadToolName, map[string]any{"handle": "@" + f.handle})
	require.Equal(t, "Lead "+f.handle+" has no messages yet.", got)
}

func TestSearchResult(t *testing.T) {
	t.Parallel()
	hits := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("hit %d\n", i)
		}
		return out
	}
	tests := map[string]struct {
		hits, capped []string
		want         string
	}{
		"nothing":        {want: "No matches."},
		"only capped":    {capped: []string{"a"}, want: "No matches.\nOnly the newest 500 messages of each lead were searched, so older ones in a weren't.\n"},
		"exactly at cap": {hits: hits(maxSearchHits), want: strings.Join(hits(maxSearchHits), "")},
		"one past cap":   {hits: hits(maxSearchHits + 1), want: strings.Join(hits(maxSearchHits), "") + "... 1 more hits; narrow the pattern, kind or handle.\n"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, searchResult(tt.hits, tt.capped))
		})
	}
}

func TestSessionReadRefusesWhatIsntOneOfYourLeads(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	tests := map[string]map[string]any{
		"an unknown handle":  {"handle": "nobody"},
		"an unknown message": {"handle": f.handle, "message_id": "nope"},
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := runTool(t, f.chiefLeadTool(t, SessionReadToolName), f.chief.ID, input)
			require.True(t, resp.IsError, resp.Content)
		})
	}
}

func TestTheChiefsPromptCoversTheLeadTools(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"`lead_list`", "`session_search`", "`session_read`", "`lead_close`", "After a restart, list interrupted leads and resume those the user confirms."} {
		require.Contains(t, chiefSection, want)
	}
}

func TestSessionSearchLeavesOutClosedLeadsUnlessAsked(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	markLeadClosed(t, f.env, f.leadID, time.Now())

	tests := map[string]struct {
		input map[string]any
		want  string
	}{
		"closed left out":     {input: map[string]any{"pattern": "fix it"}, want: `^No matches\.$`},
		"include_closed set":  {input: map[string]any{"pattern": "fix it", "include_closed": true}, want: `^` + f.handle + ` `},
		"named by its handle": {input: map[string]any{"pattern": "fix it", "handle": f.handle}, want: `^` + f.handle + ` `},
		"named by a glob":     {input: map[string]any{"pattern": "fix it", "handle": "fix-*"}, want: `^` + f.handle + ` `},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Regexp(t, tt.want, f.leadTool(t, SessionSearchToolName, tt.input))
		})
	}
}

func TestSessionSearchCarriesOnPastEachLeadItSkips(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	docs, _ := f.startLead(t, "tidy the docs", "Tidy the docs")
	markLeadClosed(t, f.env, f.leadID, time.Now())

	tests := map[string]map[string]any{
		"past a closed lead":              {"pattern": "tidy"},
		"past a lead the glob leaves out": {"pattern": "tidy", "handle": "tidy-*", "include_closed": true},
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Regexp(t, `^`+docs+` message=\S+ pos=0 user: tidy the docs\n$`, f.leadTool(t, SessionSearchToolName, input))
		})
	}
}

func TestSessionSearchCarriesOnPastEachPartItSkips(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	_, err := f.env.messages.Create(t.Context(), f.leadID, message.CreateMessageParams{
		Role: message.Assistant, Parts: []message.ContentPart{
			message.TextContent{Text: "listing files"},
			message.ToolCall{ID: "tc-1", Name: "bash", Input: `{"command":"ls files"}`, Finished: true},
		},
	})
	require.NoError(t, err)

	got := f.leadTool(t, SessionSearchToolName, map[string]any{"pattern": "files", "kind": "tool_call"})
	require.Regexp(t, `^\S+ message=\S+ pos=2 tool_call: bash \{"command":"ls files"\}\n$`, got)
}

func TestSessionSearchScansOnlyEachLeadsNewestMessages(t *testing.T) {
	t.Parallel()
	f := newLeadQuestionFixture(t)
	for i := range maxSearchMessages {
		_, err := f.env.messages.Create(t.Context(), f.leadID, message.CreateMessageParams{
			Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: fmt.Sprintf("step %d", i)}},
		})
		require.NoError(t, err)
	}

	old := f.leadTool(t, SessionSearchToolName, map[string]any{"pattern": "fix it"})
	recent := f.leadTool(t, SessionSearchToolName, map[string]any{"pattern": "step 499$", "regex": true})

	note := fmt.Sprintf("Only the newest %d messages of each lead were searched, so older ones in %s weren't.", maxSearchMessages, f.handle)
	require.Equal(t, "No matches.\n"+note+"\n", old, "the brief is older than the newest messages")
	require.Regexp(t, ` pos=501 agent: step 499\n`+regexp.QuoteMeta(note)+`\n$`, recent, "positions count from the session's first message")
}
