package remote_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/agent"
	agenttools "github.com/Broderick-Westrope/anvil/internal/agent/tools"
	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/mcpauth"
	"github.com/Broderick-Westrope/anvil/internal/message"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiconv"
	"github.com/Broderick-Westrope/anvil/internal/workspace/remote"
)

func wireMessage(t *testing.T, id, sessionID, text string) api.Message {
	t.Helper()
	m, err := apiconv.Message(message.Message{
		ID: id, SessionID: sessionID, Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: text}},
	})
	require.NoError(t, err)
	return m
}

func TestSaveSessionSavesTheTitleAsCustom(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("session.rename", api.Session{ID: "s", Title: "New", TitleIsCustom: true})

	saved, err := attach(t, f).SaveSession(t.Context(), session.Session{ID: "s", Title: "New"})

	require.NoError(t, err)
	require.Equal(t, "New", saved.Title)
	require.True(t, saved.TitleIsCustom)
	require.Equal(t, []map[string]any{{"id": "s", "title": "New", "custom": true}}, f.callsTo("session.rename"))
}

func TestSaveSessionReportsAFailedRename(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("session.rename", api.Session{ID: "s", Title: "New"})
	f.fail("session.rename", "gone")

	saved, err := attach(t, f).SaveSession(t.Context(), session.Session{ID: "s", Title: "New"})

	require.ErrorContains(t, err, "gone")
	require.Empty(t, saved.ID)
}

func TestListUserMessagesComeFromTheServer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("message.list_user", []api.Message{wireMessage(t, "m1", "s", "hello")})

	msgs, err := attach(t, f).ListUserMessages(t.Context(), "s")

	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.Equal(t, "hello", msgs[0].Content().Text)
}

func TestListUserMessagesReportsAFailedCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("message.list_user", "down")

	_, err := attach(t, f).ListUserMessages(t.Context(), "s")

	require.ErrorContains(t, err, "down")
}

func TestGetBranchPathReturnsTheBranchsMessages(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("message.branch_path", api.Messages{Messages: []api.Message{wireMessage(t, "m1", "s", "a"), wireMessage(t, "m2", "s", "b")}})

	msgs, err := attach(t, f).GetBranchPath(t.Context(), "m2")

	require.NoError(t, err)
	require.Equal(t, []string{"m1", "m2"}, []string{msgs[0].ID, msgs[1].ID})
}

func TestGetBranchPathReportsAFailedCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.fail("message.branch_path", "down")

	_, err := attach(t, f).GetBranchPath(t.Context(), "m2")

	require.ErrorContains(t, err, "down")
}

func TestGetBranchPathReportsMessagesItCantDecode(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("message.branch_path", api.Messages{Messages: []api.Message{{ID: "m1", Parts: []byte(`{}`)}}})

	_, err := attach(t, f).GetBranchPath(t.Context(), "m1")

	require.ErrorContains(t, err, "decode parts of message m1")
}

func TestWriteMetadataEntryWritesOnTheCurrentLeaf(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	params := message.CreateMessageParams{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "note"}}}

	require.NoError(t, w.WriteMetadataEntry(t.Context(), "s", params))
	calls := f.callsTo("message.write_metadata")
	require.Len(t, calls, 1)
	require.Equal(t, "s", calls[0]["session_id"])

	params.ParentMessageID = "m1"
	require.ErrorContains(t, w.WriteMetadataEntry(t.Context(), "s", params), "leave ParentMessageID empty")
	require.Len(t, f.callsTo("message.write_metadata"), 1)
}

func TestAQueueEditHoldsTheQueueUntilItEnds(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.edit", map[string]any{"input": api.QueuedInput{Text: "draft"}, "hold_id": "h1"})
	w := attach(t, f)

	w.AgentEndQueueEdit("s")
	require.Empty(t, f.callsTo("queue.release"))

	in, err := w.AgentEditQueued("s", "q1")
	require.NoError(t, err)
	require.Equal(t, "draft", in.Text)
	require.Empty(t, f.callsTo("queue.release"))

	w.AgentEndQueueEdit("s")
	require.Equal(t, []map[string]any{{"hold_id": "h1"}}, f.callsTo("queue.release"))
}

func TestAFailedQueueEditTakesNothing(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.edit", map[string]any{"input": api.QueuedInput{Text: "draft"}, "hold_id": "h1"})
	f.fail("queue.edit", "sent")
	w := attach(t, f)

	in, err := w.AgentEditQueued("s", "q1")

	require.ErrorContains(t, err, "sent")
	require.Empty(t, in.Text)
	w.AgentEndQueueEdit("s")
	require.Empty(t, f.callsTo("queue.release"))
}

func TestAnOpenQueueDialogHoldsTheQueueUntilItCloses(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	hold := unique(t)
	f.result("queue.hold", map[string]any{"hold_id": hold})
	w := attach(t, f)

	w.AgentSetQueueDialogOpen("s", true)
	require.Empty(t, f.callsTo("queue.release"))
	w.AgentSetQueueDialogOpen("s", false)

	require.Equal(t, []map[string]any{{"hold_id": hold}}, f.callsTo("queue.release"))
	require.Empty(t, warnings("hold", hold))
}

func TestAFailedHoldReleaseIsLogged(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	hold := unique(t)
	f.result("queue.hold", map[string]any{"hold_id": hold})
	f.fail("queue.release", "down")
	w := attach(t, f)

	w.AgentSetQueueDialogOpen("s", true)
	w.AgentSetQueueDialogOpen("s", false)

	require.Equal(t, []string{"Failed to release an attached queue hold"}, warnings("hold", hold))
}

func TestAFailedQueueHoldHoldsNothing(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("queue.hold", map[string]any{"hold_id": "h1"})
	f.fail("queue.hold", "down")
	w := attach(t, f)

	w.AgentSetQueueDialogOpen("s", true)
	w.AgentSetQueueDialogOpen("s", false)

	require.Empty(t, f.callsTo("queue.release"))
}

func TestCancelSubagentIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent.cancel", map[string]any{"cancelled": true})

	require.True(t, attach(t, f).AgentCancelSubagent("child"))
}

func TestCancelSubagentIsFalseWhenTheCallFails(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent.cancel", map[string]any{"cancelled": true})
	f.fail("subagent.cancel", "down")

	require.False(t, attach(t, f).AgentCancelSubagent("child"))
}

func TestGetSubagentCallReadsTheStoredCall(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent_call.get", api.StoredSubagentCall{ID: "c", CreatedAt: 3000})

	got, err := attach(t, f).GetSubagentCall(t.Context(), "c")

	require.NoError(t, err)
	require.Equal(t, session.SubagentCall{ID: "c", CreatedAt: 3}, got)
}

func TestGetSubagentCallOfAnUnknownCallIsNoRows(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.mu.Lock()
	f.errs["subagent_call.get"] = &api.Error{Reason: api.ReasonNotFound, Message: "no call"}
	f.mu.Unlock()

	_, err := attach(t, f).GetSubagentCall(t.Context(), "c")

	require.ErrorIs(t, err, sql.ErrNoRows)
}

func TestCallsReturnTheServersResult(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("subagent.steer_take_back", map[string]any{"text": "taken"})
	f.result("session.carry_results", map[string]any{"leaf_id": "leaf"})
	f.result("branch_summary.start", map[string]any{"run_id": "run"})
	f.result("branch_summary.agents", []string{"summarizer"})
	f.result("branch_summary.worth", map[string]any{"worth": true})
	f.result("permission.unresolved_count", map[string]any{"count": 4})
	f.result("filetracker.last_read", map[string]any{"read_at": 1500})
	f.result("filetracker.list", []string{"/a"})
	f.result("project.init_prompt", map[string]any{"prompt": "init"})
	f.result("mcp.routes", api.MCPRoutes{Routes: []api.MCPRoute{{Server: "gh"}}, Enabled: true})
	f.result("mcp.resource_read", []api.MCPResourceContents{{URI: "u", Text: "body"}})
	f.result("mcp.resource_list", []api.MCPResource{{Server: "gh", URI: "u", Name: "notes", MIMEType: "text/plain"}})
	f.result("mcp.prompt_get", map[string]any{"text": "prompt"})
	w := attach(t, f)
	ctx := t.Context()

	text, err := w.AgentTakeBackSubagentSteer("child", "1")
	require.NoError(t, err)
	require.Equal(t, "taken", text)

	leaf, err := w.AgentCarryResults(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, "leaf", leaf)

	run, err := w.AgentStartBranchSummary(agent.BranchSummaryRequest{SessionID: "s"})
	require.NoError(t, err)
	require.Equal(t, "run", run)

	require.Equal(t, []string{"summarizer"}, w.AgentBranchSummarizers())

	worth, err := w.AgentBranchWorthSummarizing(ctx, "a", "b")
	require.NoError(t, err)
	require.True(t, worth)

	count, err := w.PermissionUnresolvedCount(ctx, time.Time{})
	require.NoError(t, err)
	require.Equal(t, 4, count)

	require.True(t, time.UnixMilli(1500).Equal(w.FileTrackerLastReadTime(ctx, "s", "/a")))

	paths, err := w.FileTrackerListReadFiles(ctx, "s")
	require.NoError(t, err)
	require.Equal(t, []string{"/a"}, paths)

	prompt, err := w.InitializePrompt()
	require.NoError(t, err)
	require.Equal(t, "init", prompt)

	routes, enabled := w.MCPRoutes()
	require.True(t, enabled)
	require.Equal(t, []agenttools.MCPRouteInfo{{Server: "gh"}}, routes)

	require.Equal(t, []workspace.MCPResource{{Server: "gh", URI: "u", Name: "notes", MIMEType: "text/plain"}}, w.MCPResources())

	contents, err := w.ReadMCPResource(ctx, "gh", "u")
	require.NoError(t, err)
	require.Equal(t, []workspace.MCPResourceContents{{URI: "u", Text: "body"}}, contents)

	got, err := w.GetMCPPrompt("gh", "p", nil)
	require.NoError(t, err)
	require.Equal(t, "prompt", got)
}

func TestCallsReportTheServersFailure(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	for _, method := range []string{
		"subagent.steer_take_back", "session.carry_results", "branch_summary.start", "branch_summary.agents",
		"branch_summary.worth", "permission.unresolved_count", "filetracker.last_read", "filetracker.list",
		"project.init_prompt", "mcp.routes", "mcp.resource_read", "mcp.prompt_get",
		"mcp.resource_list",
	} {
		f.result(method, map[string]any{})
		f.fail(method, "down")
	}
	w := attach(t, f)
	ctx := t.Context()

	_, err := w.AgentTakeBackSubagentSteer("child", "1")
	require.ErrorContains(t, err, "down")
	_, err = w.AgentCarryResults(ctx, "s")
	require.ErrorContains(t, err, "down")
	_, err = w.AgentStartBranchSummary(agent.BranchSummaryRequest{SessionID: "s"})
	require.ErrorContains(t, err, "down")
	require.Nil(t, w.AgentBranchSummarizers())
	_, err = w.AgentBranchWorthSummarizing(ctx, "a", "b")
	require.ErrorContains(t, err, "down")
	_, err = w.PermissionUnresolvedCount(ctx, time.Time{})
	require.ErrorContains(t, err, "down")
	require.True(t, w.FileTrackerLastReadTime(ctx, "s", "/a").IsZero())
	_, err = w.FileTrackerListReadFiles(ctx, "s")
	require.ErrorContains(t, err, "down")
	_, err = w.InitializePrompt()
	require.ErrorContains(t, err, "down")
	routes, enabled := w.MCPRoutes()
	require.Nil(t, routes)
	require.False(t, enabled)
	require.Empty(t, w.MCPResources())
	_, err = w.ReadMCPResource(ctx, "gh", "u")
	require.ErrorContains(t, err, "down")
	_, err = w.GetMCPPrompt("gh", "p", nil)
	require.ErrorContains(t, err, "down")
}

// TestFireAndForgetCallsLogOnlyTheirFailures covers the calls whose
// signatures leave no room for an error, so a failure shows only in the log.
func TestFireAndForgetCallsLogOnlyTheirFailures(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		method  string
		key     string
		warning string
		run     func(ctx context.Context, w *remote.Workspace, value string)
	}{
		"cancel branch summary": {
			method: "branch_summary.cancel", key: "session", warning: "Failed to cancel an attached branch summary",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.AgentCancelBranchSummary(v) },
		},
		"default small model": {
			method: "model.default_small", key: "provider", warning: "Failed to read the attached default small model",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.GetDefaultSmallModel(v) },
		},
		"record a file read": {
			method: "filetracker.record_read", key: "path", warning: "Failed to record an attached file read",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.FileTrackerRecordRead(ctx, "s", v) },
		},
		"start an LSP": {
			method: "lsp.start", key: "path", warning: "Failed to start the attached LSP",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.LSPStart(ctx, v) },
		},
		"refresh MCP tools": {
			method: "mcp.refresh", key: "name", warning: "Failed to refresh an attached MCP server",
			run: func(ctx context.Context, w *remote.Workspace, v string) { w.RefreshMCPTools(ctx, v) },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			ok := unique(t)
			failed := unique(t)

			tc.run(t.Context(), w, ok)
			f.fail(tc.method, "down")
			tc.run(t.Context(), w, failed)

			require.Empty(t, warnings(tc.key, ok))
			require.Equal(t, []string{tc.warning}, warnings(tc.key, failed))
		})
	}
}

func TestDefaultSmallModelIsTheServersAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("model.default_small", config.SelectedModel{Model: "mini", Provider: "openai"})

	require.Equal(t, config.SelectedModel{Model: "mini", Provider: "openai"}, attach(t, f).GetDefaultSmallModel("openai"))
}

func TestMCPWritesReportTheRebuildError(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		rebuildError string
		wantErr      string
	}{
		"rebuilt":        {},
		"rebuild failed": {rebuildError: "no model", wantErr: "mcp.set_enabled: rebuild the agent's models: no model"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result("mcp.set_enabled", api.ConfigWriteResult{RebuildError: tc.rebuildError})

			err := attach(t, f).DisableMCP("gh")

			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.wantErr)
			}
			require.Equal(t, []map[string]any{{"name": "gh", "enabled": false}}, f.callsTo("mcp.set_enabled"))
		})
	}
}

func TestAFailedMCPWriteReportsTheCallsError(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.result("mcp.set_enabled", api.ConfigWriteResult{RebuildError: "no model"})
	f.fail("mcp.set_enabled", "read-only")

	require.ErrorContains(t, attach(t, f).DisableMCP("gh"), "read-only")
}

func TestMCPAuthenticateReportsOnlyItsServersStagesAndWaitsForThem(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	f.respondAt("mcp.authenticate", "e.3", func() {
		time.Sleep(100 * time.Millisecond)
		f.publish(t, api.ScopeProject, api.EventMCPAuthProgress, api.MCPAuthProgress{Name: "other", Stage: "discovering"})
		f.publish(t, api.ScopeProject, api.EventMCPChanged, map[string]any{"name": "gh", "stage": "registering"})
		f.publish(t, api.ScopeProject, api.EventMCPAuthProgress, api.MCPAuthProgress{Name: "gh", Stage: "exchanging"})
	})
	w := attach(t, f)
	var stages []mcpauth.Stage
	started := time.Now()

	err := w.MCPAuthenticate(t.Context(), "gh", nil, func(s mcpauth.Stage, _ string) { stages = append(stages, s) })

	require.NoError(t, err)
	require.Equal(t, []mcpauth.Stage{mcpauth.StageExchanging}, stages)
	require.Less(t, time.Since(started), time.Second, "returns once its events arrive, not at the timeout")
}

func TestPermissionRulesOnlyCrossTheContractAsAllowRules(t *testing.T) {
	t.Parallel()
	w := attach(t, newFakeServer(t))

	require.NoError(t, w.PermissionGrantSession("s", "bash", "ls", config.PermissionAllow))
	require.ErrorContains(t, w.PermissionGrantSession("s", "bash", "ls", config.PermissionDeny), "only allow rules")
	require.ErrorContains(t, w.PermissionGrantForever("bash", "ls", config.PermissionAsk, config.ScopeGlobal), "only allow rules")
}

func TestPermissionGrantSendsTheRuleRecordedForThePrompt(t *testing.T) {
	t.Parallel()
	type grant struct {
		forever            bool
		session, tool, pat string
	}
	tests := map[string]struct {
		grants  []grant
		session string
		tool    string
		want    map[string]any
	}{
		"no rule": {
			session: "s1", tool: "bash",
			want: map[string]any{"decision": "allow_once"},
		},
		"the same session rule twice keeps both patterns": {
			grants:  []grant{{session: "s1", tool: "bash", pat: "ls"}, {session: "s1", tool: "bash", pat: "cat"}},
			session: "s1", tool: "bash",
			want: map[string]any{"decision": "allow_session", "tool_pattern": "bash", "input_patterns": []any{"ls", "cat"}},
		},
		"a rule for another session starts over": {
			grants:  []grant{{session: "s1", tool: "bash", pat: "ls"}, {session: "s2", tool: "bash", pat: "cat"}},
			session: "s2", tool: "bash",
			want: map[string]any{"decision": "allow_session", "tool_pattern": "bash", "input_patterns": []any{"cat"}},
		},
		"a rule for another tool starts over": {
			grants:  []grant{{session: "s1", tool: "bash", pat: "ls"}, {session: "s1", tool: "edit", pat: "*.go"}},
			session: "s1", tool: "edit",
			want: map[string]any{"decision": "allow_session", "tool_pattern": "edit", "input_patterns": []any{"*.go"}},
		},
		"a forever rule after a session rule starts over": {
			grants:  []grant{{session: "s1", tool: "bash", pat: "ls"}, {forever: true, tool: "bash", pat: "cat"}},
			session: "s1", tool: "bash",
			want: map[string]any{"decision": "allow_forever", "tool_pattern": "bash", "input_patterns": []any{"cat"}, "scope": "global"},
		},
		"a forever rule applies in any session": {
			grants:  []grant{{forever: true, tool: "bash", pat: "ls"}},
			session: "s9", tool: "bash",
			want: map[string]any{"decision": "allow_forever", "tool_pattern": "bash", "input_patterns": []any{"ls"}, "scope": "global"},
		},
		"a rule for another tool than the prompt's is not sent": {
			grants:  []grant{{session: "s1", tool: "bash", pat: "ls"}},
			session: "s1", tool: "edit",
			want: map[string]any{"decision": "allow_once"},
		},
		"a session rule for another session than the prompt's is not sent": {
			grants:  []grant{{session: "s1", tool: "bash", pat: "ls"}},
			session: "s2", tool: "bash",
			want: map[string]any{"decision": "allow_once"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			w := attach(t, f)
			for _, g := range tc.grants {
				if g.forever {
					require.NoError(t, w.PermissionGrantForever(g.tool, g.pat, config.PermissionAllow, config.ScopeGlobal))
				} else {
					require.NoError(t, w.PermissionGrantSession(g.session, g.tool, g.pat, config.PermissionAllow))
				}
			}
			id := unique(t)

			w.PermissionGrant(permission.PermissionRequest{ID: id, SessionID: tc.session, ToolName: tc.tool})

			want := map[string]any{"id": id}
			for k, v := range tc.want {
				want[k] = v
			}
			require.Equal(t, []map[string]any{want}, f.callsTo("permission.answer"))
			require.Empty(t, warnings("id", id))
		})
	}
}

func TestPermissionGrantUsesARuleOnce(t *testing.T) {
	t.Parallel()
	f := newFakeServer(t)
	w := attach(t, f)
	require.NoError(t, w.PermissionGrantSession("s1", "bash", "ls", config.PermissionAllow))

	w.PermissionGrant(permission.PermissionRequest{ID: "1", SessionID: "s1", ToolName: "bash"})
	w.PermissionGrant(permission.PermissionRequest{ID: "2", SessionID: "s1", ToolName: "bash"})

	answers := f.callsTo("permission.answer")
	require.Len(t, answers, 2)
	require.Equal(t, "allow_session", answers[0]["decision"])
	require.Equal(t, "allow_once", answers[1]["decision"])
}

func TestPermissionGrantLogsAFailedAnswerAndAnUnsavedRule(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		fail       bool
		ruleError  string
		idWarning  []string
		ruleLogged bool
	}{
		"answered":       {},
		"rule not saved": {ruleError: "bad pattern", ruleLogged: true},
		"answer failed":  {fail: true, ruleError: "bad pattern", idWarning: []string{"Failed to answer an attached permission prompt"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServer(t)
			f.result("permission.answer", api.PermissionAnswerResult{RuleError: tc.ruleError})
			if tc.fail {
				f.fail("permission.answer", "down")
			}
			id := unique(t)
			tool := unique(t)

			attach(t, f).PermissionGrant(permission.PermissionRequest{ID: id, SessionID: "s", ToolName: tool})

			require.Equal(t, tc.idWarning, warnings("id", id))
			require.Equal(t, tc.ruleLogged, slices.Contains(warnings("tool", tool), "Permission rule not saved (allowed once)"))
		})
	}
}
