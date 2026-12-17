package remote_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Broderick-Westrope/anvil/internal/api"
	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
)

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
