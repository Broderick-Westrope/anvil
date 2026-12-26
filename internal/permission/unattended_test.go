package permission

import (
	"testing"
	"testing/synctest"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

func TestRuleDenialInAutoApprovedSessionIsUnattended(t *testing.T) {
	t.Parallel()
	denyRm := append(confirmRules(), config.PermissionRule{ToolPattern: "bash", SubRules: []config.PermissionSubRule{{InputPattern: "rm *", Action: config.PermissionDeny}}})
	tests := map[string]struct {
		input   string
		inherit bool
	}{
		"confirm rule":               {input: "gh pr comment 7 --body hi"},
		"deny rule":                  {input: "rm -rf /nowhere"},
		"confirm rule in a subagent": {input: "gh pr comment 7 --body hi", inherit: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newYoloBouncerHarness(t, nil, "", config.YoloOff, denyRm)
			if tc.inherit {
				h.svc.AutoApproveSession("parent")
				h.svc.InheritAutoApproveSession("parent", "session")
			} else {
				h.svc.AutoApproveSession("session")
			}
			r, err := h.svc.Request(testCtx(t), h.req("call", tc.input))
			require.NoError(t, err)
			require.False(t, r.Granted)
			require.True(t, r.Unattended)
		})
	}
}

func TestDenialInWatchedSessionIsNotUnattended(t *testing.T) {
	t.Parallel()
	t.Run("deny rule", func(t *testing.T) {
		t.Parallel()
		h := newYoloBouncerHarness(t, nil, "", config.YoloStandard, []config.PermissionRule{{ToolPattern: "bash", SubRules: []config.PermissionSubRule{{InputPattern: "rm *", Action: config.PermissionDeny}}}})
		r, err := h.svc.Request(testCtx(t), h.req("call", "rm -rf /nowhere"))
		require.NoError(t, err)
		require.False(t, r.Granted)
		require.False(t, r.Unattended)
	})
	t.Run("the human says no", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newYoloBouncerHarness(t, nil, "", config.YoloOff, confirmRules())
			done := requestAsync(testCtx(t), h.svc, h.req("call", "gh pr comment 7 --body hi"))
			h.svc.Deny(waitPrompt(t, h.events), "not now")
			r := waitResult(t, done)
			require.NoError(t, r.err)
			require.False(t, r.result.Granted)
			require.False(t, r.result.Unattended)
		})
	})
}

func TestYoloAutoBlocksRulesWithoutAsking(t *testing.T) {
	t.Parallel()
	denyRm := append(confirmRules(), config.PermissionRule{ToolPattern: "bash", SubRules: []config.PermissionSubRule{{InputPattern: "rm *", Action: config.PermissionDeny}}})
	tests := map[string]struct {
		input string
		rule  string
	}{
		"confirm rule": {input: "gh pr comment 7 --body hi", rule: "gh pr comment *"},
		"deny rule":    {input: "rm -rf /nowhere", rule: "rm *"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newYoloBouncerHarness(t, nil, "", config.YoloAuto, denyRm)
			r, err := h.svc.Request(testCtx(t), h.req("call", tc.input))
			require.NoError(t, err)
			require.False(t, r.Granted)
			require.True(t, r.Unattended)
			require.Contains(t, r.Reason, tc.rule)
		})
	}
}

func TestYoloAutoApprovesAsks(t *testing.T) {
	t.Parallel()
	h := newYoloBouncerHarness(t, nil, "", config.YoloAuto, confirmRules())
	r, err := h.svc.Request(testCtx(t), h.req("call", "go test ./..."))
	require.NoError(t, err)
	require.True(t, r.Granted)
}
